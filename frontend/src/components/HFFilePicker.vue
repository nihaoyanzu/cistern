<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api/client'
import { fmtBytes } from '@/lib/format'

const props = defineProps<{ visible: boolean; repo: string }>()
const { t } = useI18n()
const emit = defineEmits<{ close: []; submitted: [count: number] }>()
const files = ref<{ path: string; size: number; url: string }[]>([])
const selected = ref<string[]>([])
const query = ref('')
const error = ref('')
const loading = ref(false)
const submitting = ref(false)
const nextCursor = ref('')
let requestGeneration = 0
const selector = computed(() => props.repo.replace(/^https?:\/\/[^/]+/, '').split(':').slice(1).join(':').replace(/\/$/, ''))
const shown = computed(() => files.value.filter(f => f.path.toLowerCase().includes(query.value.toLowerCase())))
function matchesSelector(path: string): boolean {
  return path === selector.value || path.startsWith(selector.value + '/') || (!selector.value.includes('/') && path.split('/').pop()?.toLowerCase() === selector.value.toLowerCase())
}
function addSelectorMatches(pageFiles: typeof files.value) {
  if (!selector.value) return
  const next = new Set(selected.value)
  for (const file of pageFiles) if (matchesSelector(file.path)) next.add(file.url)
  selected.value = [...next]
}
watch(() => [props.visible, props.repo], async () => {
  const generation = ++requestGeneration
  if (!props.visible || !props.repo) return
  files.value = []
  selected.value = []
  nextCursor.value = ''
  query.value = ''
  error.value = ''
  loading.value = true
  try {
    const page = await api.getHFFiles(props.repo)
    if (generation !== requestGeneration) return
    files.value = page.files
    nextCursor.value = page.next_cursor || ''
    if (selector.value) {
      addSelectorMatches(page.files)
      query.value = selector.value
      if (!selected.value.length && !nextCursor.value) error.value = t('hfPicker.notFound', { path: selector.value })
    }
  }
  catch (e: any) { if (generation === requestGeneration) error.value = e.message || String(e) }
  finally { if (generation === requestGeneration) loading.value = false }
}, { immediate: true })
async function loadMore() {
  if (!nextCursor.value || loading.value) return
  const generation = requestGeneration
  const cursor = nextCursor.value
  loading.value = true
  try {
    const page = await api.getHFFiles(props.repo, cursor)
    if (generation !== requestGeneration) return
    files.value.push(...page.files)
    nextCursor.value = page.next_cursor || ''
    if (selector.value) {
      addSelectorMatches(page.files)
      if (!selected.value.length && !nextCursor.value) error.value = t('hfPicker.notFound', { path: selector.value })
    }
  } catch (e: any) { if (generation === requestGeneration) error.value = e.message || String(e) }
  finally { if (generation === requestGeneration) loading.value = false }
}
async function submit() {
  submitting.value = true
  try {
    const result = await api.prefetch(selected.value, undefined, 'huggingface')
    emit('submitted', result.enqueued)
    emit('close')
  } catch (e: any) { error.value = e.message || String(e) }
  finally { submitting.value = false }
}
</script>
<template>
  <Teleport to="body">
    <div v-if="visible" class="fixed inset-0 z-[100] flex items-center justify-center bg-black/50 p-4">
      <section class="ui-panel flex max-h-[85vh] w-full max-w-2xl flex-col p-5">
        <h2 class="text-base font-semibold">{{ t('hfPicker.title') }}</h2>
        <p class="mt-1 truncate text-sm text-muted">{{ repo }}</p>
        <input v-model="query" class="ui-input my-3" :placeholder="t('hfPicker.searchPlaceholder')" />
        <p v-if="loading" class="text-sm text-muted">{{ t('hfPicker.loading') }}</p>
        <p v-if="error" class="text-sm text-danger">{{ error }}</p>
        <div class="min-h-0 flex-1 overflow-auto">
          <label v-for="file in shown" :key="file.url" class="flex cursor-pointer items-center gap-3 border-b border-line/60 py-2 text-sm">
            <input v-model="selected" type="checkbox" :value="file.url" class="accent-accent" />
            <span class="min-w-0 flex-1 break-all font-mono">{{ file.path }}</span>
            <span class="shrink-0 text-muted">{{ fmtBytes(file.size) }}</span>
          </label>
        </div>
        <button v-if="nextCursor" class="ui-btn mt-3" :disabled="loading" @click="loadMore">{{ loading ? t('hfPicker.loading') : t('hfPicker.loadMore') }}</button>
        <p v-if="selector && nextCursor && selected.length" class="mt-2 text-xs text-muted">{{ t('hfPicker.moreHint') }}</p>
        <div class="mt-4 flex justify-end gap-2">
          <button class="ui-btn" @click="emit('close')">{{ t('common.cancel') }}</button>
          <button class="ui-btn-primary" :disabled="!selected.length || submitting" @click="submit">{{ t('hfPicker.download', { n: selected.length }) }}</button>
        </div>
      </section>
    </div>
  </Teleport>
</template>
