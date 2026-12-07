<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { api } from '@/api/client'
import { fmtBytes } from '@/lib/format'

const props = defineProps<{ visible: boolean; repo: string }>()
const emit = defineEmits<{ close: []; submitted: [count: number] }>()
const files = ref<{ path: string; size: number; url: string }[]>([])
const selected = ref<string[]>([])
const query = ref('')
const error = ref('')
const loading = ref(false)
const submitting = ref(false)
const nextCursor = ref('')
const selector = computed(() => props.repo.replace(/^https?:\/\/[^/]+/, '').split(':').slice(1).join(':').replace(/\/$/, ''))
const shown = computed(() => files.value.filter(f => f.path.toLowerCase().includes(query.value.toLowerCase())))
watch(() => [props.visible, props.repo], async () => {
  if (!props.visible || !props.repo) return
  files.value = []
  selected.value = []
  nextCursor.value = ''
  query.value = ''
  error.value = ''
  loading.value = true
  try {
    const page = await api.getHFFiles(props.repo)
    files.value = page.files
    nextCursor.value = page.next_cursor || ''
    if (selector.value) {
      selected.value = files.value
        .filter(f => f.path === selector.value || f.path.startsWith(selector.value + '/') || (!selector.value.includes('/') && f.path.split('/').pop()?.toLowerCase() === selector.value.toLowerCase()))
        .map(f => f.url)
      query.value = selector.value
      if (!selected.value.length && !nextCursor.value) error.value = `未找到文件 / File not found: ${selector.value}`
    }
  }
  catch (e: any) { error.value = e.message || String(e) }
  finally { loading.value = false }
}, { immediate: true })
async function loadMore() {
  if (!nextCursor.value || loading.value) return
  loading.value = true
  try {
    const page = await api.getHFFiles(props.repo, nextCursor.value)
    files.value.push(...page.files)
    nextCursor.value = page.next_cursor || ''
    if (selector.value) {
      selected.value = files.value
        .filter(f => f.path === selector.value || f.path.startsWith(selector.value + '/') || (!selector.value.includes('/') && f.path.split('/').pop()?.toLowerCase() === selector.value.toLowerCase()))
        .map(f => f.url)
      if (!selected.value.length && !nextCursor.value) error.value = `未找到文件 / File not found: ${selector.value}`
    }
  } catch (e: any) { error.value = e.message || String(e) }
  finally { loading.value = false }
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
        <h2 class="text-base font-semibold">选择下载文件 / Select files</h2>
        <p class="mt-1 truncate text-sm text-muted">{{ repo }}</p>
        <input v-model="query" class="ui-input my-3" placeholder="搜索文件或量化版本 / Search files" />
        <p v-if="loading" class="text-sm text-muted">加载中…</p>
        <p v-if="error" class="text-sm text-danger">{{ error }}</p>
        <div class="min-h-0 flex-1 overflow-auto">
          <label v-for="file in shown" :key="file.url" class="flex cursor-pointer items-center gap-3 border-b border-line/60 py-2 text-sm">
            <input v-model="selected" type="checkbox" :value="file.url" class="accent-accent" />
            <span class="min-w-0 flex-1 break-all font-mono">{{ file.path }}</span>
            <span class="shrink-0 text-muted">{{ fmtBytes(file.size) }}</span>
          </label>
        </div>
        <button v-if="nextCursor" class="ui-btn mt-3" :disabled="loading" @click="loadMore">{{ loading ? '加载中…' : '加载更多文件 / Load more files' }}</button>
        <div class="mt-4 flex justify-end gap-2">
          <button class="ui-btn" @click="emit('close')">取消 / Cancel</button>
          <button class="ui-btn-primary" :disabled="!selected.length || submitting || (Boolean(selector) && Boolean(nextCursor))" @click="submit">下载所选文件 / Download ({{ selected.length }})</button>
        </div>
      </section>
    </div>
  </Teleport>
</template>
