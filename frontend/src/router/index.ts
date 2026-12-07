import { createRouter, createWebHistory } from 'vue-router'
import { getToken } from '@/api/client'
import { i18n } from '@/i18n'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/',
      name: 'guide',
      component: () => import('@/views/Guide.vue'),
      meta: { public: true, titleKey: 'guide.title' },
    },
    // 兼容旧链接；说明页始终在 /
    { path: '/guide', redirect: '/' },
    {
      path: '/login',
      name: 'login',
      component: () => import('@/views/Login.vue'),
      meta: { public: true, titleKey: 'login.loginBtn' },
    },
    {
      path: '/dashboard',
      name: 'dashboard',
      component: () => import('@/views/Dashboard.vue'),
      meta: { titleKey: 'dashboard.title' },
    },
    {
      path: '/access',
      name: 'access',
      component: () => import('@/views/RecentAccess.vue'),
      meta: { titleKey: 'access.title' },
    },
    {
      path: '/platform',
      name: 'platform',
      component: () => import('@/views/Platform.vue'),
      meta: { titleKey: 'platform.title', module: 'pypi' },
    },
    {
      path: '/settings',
      name: 'settings',
      component: () => import('@/views/SystemSettings.vue'),
      meta: { titleKey: 'system.title' },
    },
    { path: '/rate-limit', redirect: { path: '/settings', query: { tab: 'rate' } } },
    { path: '/cache', redirect: { path: '/settings', query: { tab: 'cache' } } },
    {
      path: '/queue',
      name: 'queue',
      component: () => import('@/views/Queue.vue'),
      meta: { titleKey: 'queue.title', module: 'pypi' },
    },
    {
      path: '/packages',
      name: 'packages',
      component: () => import('@/views/Packages.vue'),
      meta: { titleKey: 'packages.title', module: 'pypi' },
    },
    {
      path: '/prefetch',
      name: 'prefetch',
      component: () => import('@/views/Prefetch.vue'),
      meta: { titleKey: 'prefetch.title', module: 'pypi' },
    },
  ],
})

router.beforeEach((to) => {
  if (to.meta.public) return true
  if (!getToken()) return { name: 'login', query: { redirect: to.fullPath } }
  return true
})

// 标题与 <html lang> 都依赖当前语言：切换语言时也要重算，
// 否则英文界面里标签页标题仍是中文，且读屏/浏览器仍按中文处理。
export function applyDocumentMeta(to: { meta: Record<string, unknown> }) {
  const locale = String((i18n.global.locale as unknown as { value: string }).value)
  document.documentElement.lang = locale === 'en' ? 'en' : 'zh-CN'
  const key = typeof to.meta.titleKey === 'string' ? to.meta.titleKey : ''
  document.title = key ? `${String(i18n.global.t(key))} · Cistern` : 'Cistern'
}

router.afterEach((to) => {
  applyDocumentMeta(to)
})

export default router
