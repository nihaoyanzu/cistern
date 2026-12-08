<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import EmptyState from '@/components/EmptyState.vue'
import PaginationBar from '@/components/PaginationBar.vue'
import ModalDialog from '@/components/ModalDialog.vue'
import HFFilePicker from '@/components/HFFilePicker.vue'
import TableHeaderFilter, { type TableFilterOption } from '@/components/TableHeaderFilter.vue'
import { api } from '@/api/client'
import { usePagination } from '@/composables/usePagination'
import { useSelection } from '@/composables/useSelection'
import { fmtBytes, fmtTime } from '@/lib/format'
import { useToastStore } from '@/stores/toast'
import { isKnownModule, MODULE_BY_ID, MODULES } from '@/modules/registry'
import type { PackageSummary, PackageDetail } from '@/types/api'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const toast = useToastStore()
const loading = ref(false)
const detailLoading = ref(false)
const q = ref('')
const showDeleteModal = ref(false)
const showHFPicker = ref(false)
const hfRepo = ref('')
const pendingDeleteKeys = ref<string[]>([])
const packages = ref<PackageSummary[]>([])
const matchTotal = ref(0)
const listPage = ref(1)
const listSize = ref(20)
const catalogSize = ref(0)
const catalogReady = ref(false)
const catalogRefreshing = ref(false)
const catalogError = ref('')
const catalogPullDone = ref(0)
const catalogPullTotal = ref(0)
const selected = ref('')
const detail = ref<PackageDetail | null>(null)
const showUpstream = ref(true)

let catalogPoll: number | undefined

const moduleId = computed(() => {
  const raw = route.query.module
  const mod = String(Array.isArray(raw) ? raw[0] : raw || '')
  if (isKnownModule(mod) && MODULE_BY_ID[mod]?.nav.catalog) return mod
  return MODULES.find((d) => d.nav.catalog)?.id || 'pypi'
})

const currentDesc = computed(() => MODULE_BY_ID[moduleId.value] || MODULES[0])
const isLocalMode = computed(() => currentDesc.value.catalogMode === 'local')
const canPrefetchVersion = computed(() => {
  // npm 预取靠 lockfile，版本芯片不触发预取
  if (moduleId.value === 'npm') return false
  return currentDesc.value.nav.prefetch
})

const showVersions = computed(() => {
  if (!isLocalMode.value) return true
  return (detail.value?.versions || []).length > 0 || canPrefetchVersion.value
})

const pageTitle = computed(() =>
  isLocalMode.value ? t(currentDesc.value.nav.catalogLabelKey) : t('packages.title'),
)
const searchPlaceholder = computed(() =>
  isLocalMode.value ? t('packages.localPlaceholder') : t('packages.placeholder'),
)

const listPageCount = computed(() => Math.max(1, Math.ceil(matchTotal.value / listSize.value) || 1))

const pullProgress = computed(() => {
  if (!catalogRefreshing.value) return ''
  const done = catalogPullDone.value
  const total = catalogPullTotal.value
  if (total > 0) {
    const pct = Math.min(100, Math.round((done / total) * 100))
    // 中英文通用：不要写死全角括号，英文界面会混出中文标点
    return `${fmtBytes(done)} / ${fmtBytes(total)} · ${pct}%`
  }
  if (done > 0) return fmtBytes(done)
  return ''
})

const catalogHint = computed(() => {
  if (isLocalMode.value) {
    if (matchTotal.value > 0) return t('packages.packagesCount', { n: matchTotal.value })
    return ''
  }
  if (catalogRefreshing.value && catalogSize.value > 0) {
    return t('packages.updating') + ` ${catalogSize.value}`
  }
  if (catalogRefreshing.value) {
    const progress = pullProgress.value
    return progress ? t('packages.indexPullingProgress', { progress }) : t('packages.indexPulling')
  }
  // 无关键字时 total 是本地缓存包数；有关键字时 catalog_size 是全站目录规模
  if (!q.value.trim() && matchTotal.value > 0) {
    return t('packages.localCachedCount', { n: matchTotal.value })
  }
  if (catalogReady.value && catalogSize.value > 0) return t('packages.packagesCount', { n: catalogSize.value })
  if (catalogError.value) return t('packages.indexUnavailable')
  return ''
})

const filteredHint = computed(() => {
  if (isLocalMode.value) {
    if (q.value.trim() && matchTotal.value >= 0) {
      return t('packages.matchCount', { n: matchTotal.value })
    }
    return catalogHint.value
  }
  if (!q.value.trim()) return catalogHint.value
  if (matchTotal.value <= 0 && !packages.value.length) return catalogHint.value
  const match = t('packages.matchCount', { n: matchTotal.value })
  return catalogHint.value ? `${match} · ${catalogHint.value}` : match
})

const emptyTitle = computed(() => {
  if (loading.value) return t('common.loading')
  if (isLocalMode.value) {
    if (q.value.trim()) return t('packages.noMatch')
    return t('packages.localEmpty')
  }
  if (!catalogReady.value && catalogRefreshing.value) return t('packages.indexPreparing')
  if (q.value.trim()) return t('packages.noMatch')
  return t('packages.localEmpty')
})

const emptyDesc = computed(() => {
  if (loading.value) return ''
  if (isLocalMode.value) {
    if (q.value.trim()) return ''
    return t('packages.localEmptyHint')
  }
  if (!catalogReady.value && catalogRefreshing.value) {
    return catalogSize.value > 0 ? t('packages.loadedCount', { n: catalogSize.value }) : t('packages.firstPull')
  }
  if (catalogError.value) return catalogError.value
  if (q.value.trim()) return ''
  return t('packages.localBrowseHint')
})

function applyCatalogMeta(res: {
  catalog_size?: number
  catalog_ready?: boolean
  catalog_refreshing?: boolean
  catalog_error?: string
  catalog_pull_done?: number
  catalog_pull_total?: number
}) {
  catalogSize.value = res.catalog_size || 0
  catalogReady.value = !!res.catalog_ready
  catalogRefreshing.value = !!res.catalog_refreshing
  catalogError.value = res.catalog_error || ''
  catalogPullDone.value = res.catalog_pull_done || 0
  catalogPullTotal.value = res.catalog_pull_total || 0
}

function syncCatalogPoll() {
  window.clearInterval(catalogPoll)
  if (isLocalMode.value) return
  if (catalogRefreshing.value || !catalogReady.value) {
    catalogPoll = window.setInterval(() => loadList(true), 2000)
  }
}

function syncModuleFromRoute() {
  const raw = route.query.module
  const mod = String(Array.isArray(raw) ? raw[0] : raw || '')
  if (!isKnownModule(mod) || !MODULE_BY_ID[mod]?.nav.catalog) {
    router.replace({ path: '/packages', query: { module: moduleId.value } })
  }
}

let listSeq = 0
// 目录首拉可能持续数十分钟，轮询期间后端单次搜索也可能很慢（含上游探针）；
// 不用在途标记的话每 2 秒都会再叠一个请求，慢链路下会堆出十几条。
let listInflight = false

async function loadList(silent = false) {
  // 静默轮询只在上一次结束后再发；用户输入触发的请求不受限制（序号保证结果有序）
  if (silent && listInflight) return
  // 输入防抖 + 目录轮询下响应可能乱序返回，用序号丢弃过期结果
  const seq = ++listSeq
  const query = q.value.trim()
  if (!silent) loading.value = true
  listInflight = true
  try {
    const res = await api.listPackages({
      q: query || undefined,
      page: listPage.value,
      page_size: listSize.value,
      platform: moduleId.value,
    })
    if (seq !== listSeq) return
    packages.value = res.packages || []
    matchTotal.value = res.total || 0
    if (res.page && res.page > 0) listPage.value = res.page
    if (res.page_size && res.page_size > 0) listSize.value = res.page_size
    applyCatalogMeta(res)
    if (listPage.value > listPageCount.value) {
      listPage.value = listPageCount.value
    }
    if (selected.value && query && matchTotal.value === 0) {
      selected.value = ''
      detail.value = null
    }
    syncCatalogPoll()
  } catch (e: any) {
    if (seq === listSeq && !silent) toast.err(e.message || t('packages.searchFailed'))
  } finally {
    // 只有最新的那次请求能清在途标记/loading，避免旧请求提前放行下一次轮询
    if (seq === listSeq) {
      listInflight = false
      loading.value = false
    }
  }
}

function goList(p: number) {
  const next = Math.min(Math.max(1, p), listPageCount.value)
  if (next === listPage.value) return
  listPage.value = next
  loadList()
}

const files = computed(() => detail.value?.files || [])
const fileTypeFilter = ref('')
const fileTypeOptions = computed<TableFilterOption[]>(() => {
  const seen = new Set<string>()
  const opts: TableFilterOption[] = []
  for (const f of files.value) {
    const typ = String(f.type || f.kind || '').trim()
    if (!typ || seen.has(typ)) continue
    seen.add(typ)
    opts.push({ value: typ, label: typ })
  }
  return opts.sort((a, b) => a.label.localeCompare(b.label))
})
const filteredFiles = computed(() => {
  const typ = fileTypeFilter.value
  if (!typ) return files.value
  return files.value.filter((f) => String(f.type || f.kind || '') === typ)
})
const fileSel = useSelection()
const filePageKeys = computed(() => fileSlice.value.map((f) => f.key))
const selectedFileCount = computed(() => fileSel.size.value)
const allPageFilesSelected = computed(() => fileSel.allSelected(filePageKeys.value))
function togglePageFiles(checked: boolean) {
  fileSel.setAll(filePageKeys.value, checked)
}
// 包详情一次返回该包全部文件（前端分页），所以「全选」可以直接覆盖所有页
function selectAllFiles() {
  fileSel.addMany(filteredFiles.value.map((f) => f.key))
}
function toggleFile(key: string, checked: boolean, ev?: MouseEvent) {
  fileSel.toggle(key, checked, ev?.shiftKey ? filePageKeys.value : [])
}
const {
  page: filePage,
  size: fileSize,
  total: fileTotal,
  pageCount: filePageCount,
  slice: fileSlice,
  go: goFile,
  reset: resetFiles,
} = usePagination(filteredFiles, 12)

const versions = computed(() => {
  const d = detail.value
  if (!d) return [] as string[]
  if (isLocalMode.value) return d.versions || []
  return d.upstream?.versions || d.index_versions || d.versions || []
})
const {
  page: verPage,
  size: verSize,
  total: verTotal,
  pageCount: verPageCount,
  slice: verSlice,
  go: goVer,
  reset: resetVers,
} = usePagination(versions, 36)

let detailSeq = 0

async function openPackage(name: string) {
  // 连点两个包时，先发后到的旧响应会把详情覆盖成另一个包；用序号只认最后一次
  const seq = ++detailSeq
  const platform = moduleId.value
  selected.value = name
  fileSel.clear()
  detailLoading.value = true
  fileTypeFilter.value = ''
  resetFiles()
  resetVers()
  try {
    const res = await api.getPackage(name, {
      upstream: !isLocalMode.value && showUpstream.value,
      platform,
    })
    if (seq !== detailSeq) return
    detail.value = res
  } catch (e: any) {
    if (seq !== detailSeq) return
    toast.err(e.message || t('packages.loadDetailFailed'))
    detail.value = null
  } finally {
    if (seq === detailSeq) detailLoading.value = false
  }
}

function requestRemoveEntry(key: string) {
  pendingDeleteKeys.value = [key]
  showDeleteModal.value = true
}

function requestRemoveSelected() {
  if (!fileSel.size.value) return
  pendingDeleteKeys.value = [...fileSel.keys.value]
  showDeleteModal.value = true
}

// 本地模式左侧包列表：整页勾选后按包名批量删除（后端按平台 + 包名匹配全部缓存）
const pkgSel = useSelection()
const pkgPageKeys = computed(() => packages.value.map((p) => p.name))
const packageDeleteModal = ref(false)
const packagePending = ref<string[]>([])

function togglePackagePage(checked: boolean) {
  pkgSel.setAll(pkgPageKeys.value, checked)
}

function requestRemovePackages() {
  if (!pkgSel.size.value) return
  packagePending.value = [...pkgSel.keys.value]
  packageDeleteModal.value = true
}

async function confirmDeletePackages() {
  const names = packagePending.value
  if (!names.length) return
  try {
    let deleted = 0
    for (let i = 0; i < names.length; i += 200) {
      const res = await api.deletePackages(moduleId.value, names.slice(i, i + 200))
      deleted += res.deleted
    }
    toast.ok(t('packages.deletedCount', { n: deleted }))
    if (names.includes(selected.value)) {
      selected.value = ''
      detail.value = null
    }
    pkgSel.clear()
    await loadList()
    if (selected.value) await openPackage(selected.value)
  } catch (e: any) {
    toast.err(e.message || t('packages.deleteFailed'))
  } finally {
    packageDeleteModal.value = false
    packagePending.value = []
  }
}

async function confirmDelete() {
  try {
    let deleted = 0
    for (let i = 0; i < pendingDeleteKeys.value.length; i += 500) {
      const result = await api.deletePackageEntries(pendingDeleteKeys.value.slice(i, i + 500))
      deleted += result.deleted
    }
    toast.ok(t('packages.deletedCount', { n: deleted }))
    fileSel.clear()
    await loadList()
    if (selected.value) await openPackage(selected.value)
  } catch (e: any) {
    toast.err(e.message || t('packages.deleteFailed'))
  } finally {
    showDeleteModal.value = false
    pendingDeleteKeys.value = []
  }
}

function prefetchSpec(name: string, version: string): string {
  switch (moduleId.value) {
    case 'docker':
      return version.startsWith('sha256:') ? `${name}@${version}` : `${name}:${version}`
    case 'huggingface':
      return version && version !== 'main' ? `${name}@${version}` : name
    case 'goproxy':
      return `${name}@${version}`
    case 'maven':
      return `${name}:${version}`
    default:
      return `${name}==${version}`
  }
}

async function requestPrefetch(version: string) {
  if (!selected.value || !version || !canPrefetchVersion.value) return
  const spec = prefetchSpec(selected.value, version)
  if (moduleId.value === 'huggingface') {
    hfRepo.value = spec
    showHFPicker.value = true
    return
  }
  try {
    await api.prefetch([spec], undefined, moduleId.value)
    toast.ok(t('packages.submittedPrefetch', { name: spec }))
  } catch (e: any) {
    toast.err(e.message || t('prefetch.submitFailed'))
  }
}

let searchTimer: number | undefined
watch(q, () => {
  window.clearTimeout(searchTimer)
  searchTimer = window.setTimeout(() => {
    listPage.value = 1
    // 结果集变了，之前勾选的包可能已不在列表里，避免误删
    pkgSel.clear()
    loadList()
  }, 280)
})
watch(showUpstream, () => {
  if (selected.value && !isLocalMode.value) openPackage(selected.value)
})
watch(fileTypeFilter, () => {
  resetFiles()
})
watch(moduleId, () => {
  q.value = ''
  selected.value = ''
  detail.value = null
  fileTypeFilter.value = ''
  listPage.value = 1
  // 跨模块的勾选没有意义（删除是按平台 + 包名做的）
  pkgSel.clear()
  fileSel.clear()
  loadList()
})
watch(() => route.query.module, syncModuleFromRoute)

onMounted(() => {
  syncModuleFromRoute()
  loadList()
})
onUnmounted(() => {
  window.clearTimeout(searchTimer)
  window.clearInterval(catalogPoll)
})
</script>

<template>
  <div>
    <PageHeader :title="pageTitle">
      <template v-if="filteredHint" #actions>
        <span class="ui-badge-muted">{{ filteredHint }}</span>
      </template>
    </PageHeader>

    <div class="mb-4">
      <input
        v-model="q"
        class="ui-input w-full"
        :placeholder="searchPlaceholder"
        autofocus
      />
    </div>

    <div class="grid gap-4 lg:grid-cols-[minmax(280px,340px)_1fr]">
      <section class="ui-panel flex max-h-[75vh] flex-col overflow-hidden">
        <div class="ui-section-title shrink-0 border-b border-line px-4 py-2.5 !mb-0">{{ t('packages.results') }}</div>
        <div
          v-if="isLocalMode && packages.length"
          class="flex shrink-0 flex-wrap items-center gap-2 border-b border-line px-4 py-2 text-xs text-muted"
        >
          <label class="flex items-center gap-2">
            <input
              type="checkbox"
              class="accent-accent"
              :checked="pkgSel.allSelected(pkgPageKeys)"
              :indeterminate.prop="pkgSel.someSelected(pkgPageKeys)"
              :aria-label="t('packages.selectPagePackages')"
              :title="t('packages.selectPagePackages')"
              @change="togglePackagePage(($event.target as HTMLInputElement).checked)"
            />
            {{ t('packages.selectPagePackages') }}
          </label>
          <span v-if="pkgSel.size.value">{{ t('packages.selectedCount', { n: pkgSel.size.value }) }}</span>
          <button v-if="pkgSel.size.value" class="ui-btn !px-2 !py-1 text-xs" @click="pkgSel.clear()">{{ t('system.verifyClearSelection') }}</button>
          <button v-if="pkgSel.size.value" class="ui-btn-danger !px-2 !py-1 text-xs" @click="requestRemovePackages">{{ t('packages.deleteSelected') }}</button>
        </div>
        <div class="min-h-0 flex-1 overflow-y-auto">
          <div
            v-for="p in packages"
            :key="p.name"
            class="flex items-stretch border-b border-line/60 transition hover:bg-panel-2/50"
            :class="selected === p.name ? 'bg-accent/10' : ''"
          >
            <input
              v-if="isLocalMode"
              type="checkbox"
              class="accent-accent ml-3 mr-1 shrink-0 self-center"
              :checked="pkgSel.has(p.name)"
              :aria-label="t('packages.selectPackage', { name: p.name })"
              @click.stop
              @change="pkgSel.toggle(p.name, ($event.target as HTMLInputElement).checked)"
            />
            <button
              class="flex w-full flex-col gap-1 px-4 py-2.5 text-left"
              @click="openPackage(p.name)"
            >
              <div class="flex items-center justify-between gap-2">
                <span class="truncate font-medium text-fg" :title="p.name">{{ p.name }}</span>
                <span v-if="p.cached" class="ui-badge-ok shrink-0">{{ p.file_count }}</span>
                <span v-else-if="p.has_index" class="ui-badge shrink-0">{{ t('packages.versions') }}</span>
                <span v-else class="shrink-0 text-xs text-muted">—</span>
              </div>
              <div v-if="p.cached" class="truncate text-xs text-muted">
                {{ (p.versions || []).slice(0, 3).join(' · ') }}
                <span v-if="(p.versions || []).length > 3"> …</span>
              </div>
            </button>
          </div>
          <EmptyState
            v-if="!packages.length"
            :title="emptyTitle"
            :description="emptyDesc || undefined"
          />
        </div>
        <PaginationBar
          class="shrink-0"
          :page="listPage"
          :page-count="listPageCount"
          :total="matchTotal"
          :page-size="listSize"
          @update:page="goList"
        />
      </section>

      <section class="ui-panel overflow-hidden">
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-2.5">
          <h2 class="ui-section-title !mb-0 truncate" :title="selected || undefined">
            {{ selected || t('packages.detail') }}
          </h2>
          <button
            v-if="moduleId === 'huggingface' && selected"
            type="button"
            class="ui-btn !px-2 !py-1 text-xs"
            :title="t('packages.onlineDownloadHint')"
            @click="hfRepo = selected; showHFPicker = true"
          >{{ t('packages.onlineDownload') }}</button>
          <label v-if="!isLocalMode" class="flex items-center gap-2 text-xs text-muted">
            <input v-model="showUpstream" type="checkbox" class="accent-accent" />
            {{ t('packages.upstreamVersions') }}
          </label>
        </div>

        <div v-if="!selected" class="p-2">
          <EmptyState :title="t('packages.selectLeft')" />
        </div>
        <div v-else-if="detailLoading" class="p-6 text-sm text-muted">{{ t('common.loading') }}</div>
        <div v-else-if="detail" class="space-y-4 p-4">
          <div class="flex flex-wrap gap-2 text-xs">
            <span class="ui-badge-muted">{{ t('packages.files') }} {{ detail.package_count ?? 0 }}</span>
            <span class="ui-badge-muted">{{ fmtBytes(detail.total_size || 0) }}</span>
            <span class="ui-badge">{{ t('packages.local') }} {{ (detail.versions || []).length }}</span>
            <span v-if="detail.upstream" class="ui-badge-ok">
              {{ t('packages.upstream') }} {{ (detail.upstream.versions || []).length }}
            </span>
          </div>

          <div v-if="showVersions">
            <h3 class="ui-section-title">{{ t('packages.versions') }}</h3>
            <p v-if="detail.upstream_error" class="mb-2 text-sm text-danger">{{ detail.upstream_error }}</p>
            <div v-if="verSlice.length" class="flex flex-wrap gap-1.5">
              <button
                v-for="v in verSlice"
                :key="v"
                type="button"
                class="ui-chip font-mono"
                :class="(detail.versions || []).includes(v) ? 'ui-chip-active !text-ok ring-ok/30' : ''"
                :title="canPrefetchVersion ? t('packages.prefetchVersion') : undefined"
                :disabled="!canPrefetchVersion"
                @click="requestPrefetch(v)"
              >
                {{ v }}
                <span v-if="(detail.versions || []).includes(v)" class="opacity-70">✓</span>
              </button>
            </div>
            <p v-else class="text-xs text-muted">{{ t('packages.noVersions') }}</p>
            <PaginationBar
              :page="verPage"
              :page-count="verPageCount"
              :total="verTotal"
              :page-size="verSize"
              @update:page="goVer"
            />
          </div>

          <div>
            <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
              <h3 class="ui-section-title !mb-0">{{ t('packages.localFiles') }}</h3>
              <div class="flex flex-wrap items-center gap-2">
                <span v-if="selectedFileCount" class="text-xs text-muted">{{ t('packages.selectedCount', { n: selectedFileCount }) }}</span>
                <button class="ui-btn !px-2 !py-1 text-xs" :disabled="!filteredFiles.length" @click="selectAllFiles">{{ t('packages.selectAllFiles') }}</button>
                <button v-if="selectedFileCount" class="ui-btn !px-2 !py-1 text-xs" @click="fileSel.clear()">{{ t('system.verifyClearSelection') }}</button>
                <button v-if="selectedFileCount" class="ui-btn-danger !px-2 !py-1 text-xs" @click="requestRemoveSelected">{{ t('packages.deleteSelected') }}</button>
              </div>
            </div>
            <div class="overflow-x-auto">
              <table v-if="files.length" class="ui-table">
                <thead>
                  <tr>
                    <th class="w-10"><input type="checkbox" class="accent-accent" :checked="allPageFilesSelected" :indeterminate.prop="fileSel.someSelected(filePageKeys)" :aria-label="t('packages.selectPage')" :title="t('packages.selectPage')" @change="togglePageFiles(($event.target as HTMLInputElement).checked)" /></th>
                    <th>
                      <TableHeaderFilter
                        v-model="fileTypeFilter"
                        :options="fileTypeOptions"
                        :all-label="t('packages.allTypes')"
                        :aria-label="t('packages.type')"
                      />
                    </th>
                    <th>{{ t('packages.version') }}</th>
                    <th>{{ t('packages.fileName') }}</th>
                    <th>{{ t('packages.size') }}</th>
                    <th>{{ t('packages.access') }}</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody v-if="fileSlice.length">
                  <tr v-for="f in fileSlice" :key="f.key">
                    <td><input type="checkbox" class="accent-accent" :checked="fileSel.has(f.key)" :aria-label="t('packages.selectFile', { name: f.filename || f.key })" @click="toggleFile(f.key, ($event.target as HTMLInputElement).checked, $event as MouseEvent)" /></td>
                    <td><span class="ui-badge-muted">{{ f.type || f.kind }}</span></td>
                    <td class="font-mono text-xs">{{ f.version || '-' }}</td>
                    <td class="max-w-[280px]">
                      <div class="truncate font-mono text-xs" :title="f.source_url || f.filename">
                        {{ f.filename || f.source_url || f.key }}
                      </div>
                    </td>
                    <td class="whitespace-nowrap font-mono text-xs">{{ fmtBytes(f.size || 0) }}</td>
                    <td class="whitespace-nowrap text-xs text-muted">{{ fmtTime(f.last_access) }}</td>
                    <td>
                      <button class="ui-btn !px-2 !py-1 text-xs mr-1" :title="t('packages.downloadFromCacheHint')" @click="api.downloadCached(f.key, f.filename).catch(e => toast.err(e.message))">{{ t('packages.downloadFromCache') }}</button>
                      <button class="ui-btn-danger !px-2 !py-1 text-xs" @click="requestRemoveEntry(f.key)">
                        {{ t('common.delete') }}
                      </button>
                    </td>
                  </tr>
                </tbody>
              </table>
              <p v-else class="text-xs text-muted">{{ t('packages.noLocalCache') }}</p>
              <p v-if="files.length && !fileSlice.length" class="text-xs text-muted">{{ t('common.noData') }}</p>
            </div>
            <PaginationBar
              :page="filePage"
              :page-count="filePageCount"
              :total="fileTotal"
              :page-size="fileSize"
              @update:page="goFile"
            />
          </div>
        </div>
      </section>
    </div>

    <HFFilePicker :visible="showHFPicker" :repo="hfRepo" @close="showHFPicker = false" @submitted="n => toast.ok(t('prefetch.submitted', { n }))" />

    <ModalDialog
      v-model:visible="showDeleteModal"
      :title="t('common.delete')"
      :description="pendingDeleteKeys.length > 1 ? t('packages.deleteManyConfirm', { n: pendingDeleteKeys.length }) : t('packages.deleteConfirm')"
      :confirm-text="t('common.delete')"
      danger
      @confirm="confirmDelete"
      @cancel="showDeleteModal = false"
    />

    <ModalDialog
      v-model:visible="packageDeleteModal"
      :title="t('packages.deleteSelected')"
      :description="t('packages.deletePackagesConfirm', { n: packagePending.length })"
      :confirm-text="t('common.delete')"
      danger
      @confirm="confirmDeletePackages"
      @cancel="packageDeleteModal = false"
    />
  </div>
</template>
