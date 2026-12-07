import { defineStore } from 'pinia'
import { computed, ref } from 'vue'

export type ThemeMode = 'dark' | 'light' | 'system'

const STORAGE_KEY = 'cistern_theme'

function systemPrefersDark(): boolean {
  return window.matchMedia('(prefers-color-scheme: dark)').matches
}

function applyTheme(mode: ThemeMode) {
  const effective = mode === 'system' ? (systemPrefersDark() ? 'dark' : 'light') : mode
  const el = document.documentElement
  el.classList.remove('dark', 'light')
  el.classList.add(effective)
  el.style.colorScheme = effective
  // 同步浏览器地址栏配色（与 index.html 的首屏前置脚本保持一致）
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', effective === 'dark' ? '#14222b' : '#f3f7fa')
}

export const useThemeStore = defineStore('theme', () => {
  // 默认亮色；用户切换后由 localStorage 记住
  const mode = ref<ThemeMode>('light')

  const isDark = computed(() => {
    if (mode.value === 'dark') return true
    if (mode.value === 'light') return false
    return systemPrefersDark()
  })

  function init() {
    try {
      const saved = localStorage.getItem(STORAGE_KEY) as ThemeMode | null
      if (saved === 'dark' || saved === 'light' || saved === 'system') {
        mode.value = saved
      }
    } catch {}
    applyTheme(mode.value)
    window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
      if (mode.value === 'system') applyTheme('system')
    })
  }

  function set(m: ThemeMode) {
    mode.value = m
    applyTheme(m)
    try {
      localStorage.setItem(STORAGE_KEY, m)
    } catch {}
  }

  function toggle() {
    const cur = mode.value === 'system' ? (systemPrefersDark() ? 'dark' : 'light') : mode.value
    set(cur === 'dark' ? 'light' : 'dark')
  }

  return { mode, isDark, init, set, toggle }
})
