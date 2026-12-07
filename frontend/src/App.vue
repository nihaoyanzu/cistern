<script setup lang="ts">
import { computed, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppShell from './AppShell.vue'
import ToastHost from '@/components/ToastHost.vue'
import { applyDocumentMeta } from './router'

const route = useRoute()
const { locale } = useI18n()
const routeReady = computed(() => route.matched.length > 0)
const isPublic = computed(() => !!route.meta.public)

// 切语言后同步标签页标题与 <html lang>，无需再导航一次
watch(locale, () => applyDocumentMeta(route))
</script>

<template>
  <template v-if="routeReady">
    <RouterView v-if="isPublic" />
    <AppShell v-else />
  </template>
  <ToastHost />
</template>
