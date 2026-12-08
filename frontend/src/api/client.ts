import type {
  AccessListResponse,
  AccessTestResult,
  AppConfig,
  LoginResponse,
  MeResponse,
  PackageDetail,
  PackageListResponse,
  PrefetchResponse,
  CacheVerifyKeys,
  CacheVerifyReport,
  QueueResponse,
  SystemStats,
  UpdateStatus,
} from '@/types/api'

export interface PublicGuideModule {
  id: string
  enabled: boolean
}

export interface PublicGuide {
  proxy_port: string
  modules: PublicGuideModule[]
}

const TOKEN_KEY = 'cistern_session'

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || ''
}

export function setToken(token: string) {
  if (token) localStorage.setItem(TOKEN_KEY, token)
  else localStorage.removeItem(TOKEN_KEY)
}

export function clearToken() {
  localStorage.removeItem(TOKEN_KEY)
}

/** 公开页：会话失效时只清 token，不硬跳登录 */
function isPublicLocation(pathname: string): boolean {
  return (
    pathname === '/' ||
    pathname === '/guide' ||
    pathname.startsWith('/guide/') ||
    pathname === '/login' ||
    pathname.startsWith('/login/')
  )
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers || {})
  headers.set('Content-Type', 'application/json')
  const token = getToken()
  if (token) {
    headers.set('Authorization', `Bearer ${token}`)
  }
  const res = await fetch(path, { ...init, headers })
  if (res.status === 401 && !path.includes('/login')) {
    clearToken()
    const publicAPI = path.includes('/api/v1/public/')
    if (!publicAPI && !isPublicLocation(location.pathname)) {
      location.href = '/login'
    }
    throw new Error('Unauthorized')
  }
  if (!res.ok) {
    const text = await res.text()
    throw new Error(text || res.statusText)
  }
  if (res.status === 204) {
    return undefined as T
  }
  return res.json() as Promise<T>
}

export const api = {
  login: (username: string, password: string) =>
    request<LoginResponse>('/api/v1/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  getPublicGuide: () => request<PublicGuide>('/api/v1/public/guide'),
  getPublicStats: () => request<SystemStats>('/api/v1/public/stats'),
  logout: () => request<{ ok: boolean }>('/api/v1/logout', { method: 'POST' }),
  me: () => request<MeResponse>('/api/v1/me'),
  changePassword: (oldPassword: string, newPassword: string) =>
    request<{ ok: boolean }>('/api/v1/password', {
      method: 'PUT',
      body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
    }),
  getConfig: () => request<AppConfig>('/api/v1/config'),
  putConfig: (body: unknown) =>
    request<void>('/api/v1/config', { method: 'PUT', body: JSON.stringify(body) }),
  testAccess: (body: unknown) =>
    request<AccessTestResult>('/api/v1/config/test', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  getStats: () => request<SystemStats>('/api/v1/stats'),
  getAccess: (params?: { page?: number; page_size?: number; platform?: string }) => {
    const sp = new URLSearchParams()
    if (params?.page) sp.set('page', String(params.page))
    if (params?.page_size) sp.set('page_size', String(params.page_size))
    if (params?.platform) sp.set('platform', params.platform)
    const qs = sp.toString()
    return request<AccessListResponse>(`/api/v1/access${qs ? `?${qs}` : ''}`)
  },
  getQueue: (params?: {
    page?: number
    page_size?: number
    status?: string
    platform?: string
    priority?: string
  }) => {
    const sp = new URLSearchParams()
    if (params?.page) sp.set('page', String(params.page))
    if (params?.page_size) sp.set('page_size', String(params.page_size))
    if (params?.status && params.status !== 'all') sp.set('status', params.status)
    if (params?.platform) sp.set('platform', params.platform)
    if (params?.priority) sp.set('priority', params.priority)
    const qs = sp.toString()
    return request<QueueResponse>(`/api/v1/queue${qs ? `?${qs}` : ''}`)
  },
  clearCache: () => request<void>('/api/v1/cache', { method: 'DELETE' }),
  getCacheVerify: (page = 1, pageSize = 50, platform = '') =>
    request<CacheVerifyReport>(
      `/api/v1/cache/verify?page=${page}&page_size=${pageSize}&issues=1${platform ? `&platform=${encodeURIComponent(platform)}` : ''}`,
    ),
  getCacheVerifyKeys: (suggested = false) =>
    request<CacheVerifyKeys>(`/api/v1/cache/verify/keys${suggested ? '?suggested=1' : ''}`),
  startCacheVerify: (platform = '') =>
    request<{ started: boolean; total: number; platform?: string }>(
      `/api/v1/cache/verify${platform ? `?platform=${encodeURIComponent(platform)}` : ''}`,
      { method: 'POST' },
    ),
  cancelCacheVerify: () => request<{ cancelled: boolean }>('/api/v1/cache/verify', { method: 'DELETE' }),
  deletePackages: (platform: string, names: string[]) =>
    request<{ deleted: number; missing: number; packages: number }>('/api/v1/packages/delete', {
      method: 'POST',
      body: JSON.stringify({ platform, names }),
    }),
  deletePackageEntries: (keys: string[], createdAt?: Record<string, string>) =>
    request<{ deleted: number; missing: number }>('/api/v1/packages/entries/delete', {
      method: 'POST',
      body: JSON.stringify({ keys, created_at: createdAt }),
    }),
  listPackages: (params?: {
    q?: string
    page?: number
    page_size?: number
    platform?: string
  }) => {
    const sp = new URLSearchParams()
    if (params?.q) sp.set('q', params.q)
    if (params?.page) sp.set('page', String(params.page))
    if (params?.page_size) sp.set('page_size', String(params.page_size))
    if (params?.platform) sp.set('platform', params.platform)
    const qs = sp.toString()
    return request<PackageListResponse>(`/api/v1/packages${qs ? `?${qs}` : ''}`)
  },
  getPackage: (name: string, opts?: { upstream?: boolean; platform?: string }) => {
    const sp = new URLSearchParams()
    sp.set('name', name)
    sp.set('upstream', opts?.upstream === false ? '0' : '1')
    if (opts?.platform) sp.set('platform', opts.platform)
    return request<PackageDetail>(`/api/v1/packages/detail?${sp.toString()}`)
  },
  deletePackageEntry: (key: string) =>
    request<void>(`/api/v1/packages/entry?key=${encodeURIComponent(key)}`, { method: 'DELETE' }),
  getHFFiles: (repo: string, cursor?: string) => {
    const query = new URLSearchParams({ repo })
    if (cursor) query.set('cursor', cursor)
    return request<{ files: { path: string; size: number; url: string }[]; next_cursor: string }>(`/api/v1/hf/files?${query}`)
  },
  downloadCached: async (key: string, filename: string) => {
    const { url } = await request<{ url: string }>(`/api/v1/packages/entry/download?key=${encodeURIComponent(key)}`)
    const link = document.createElement('a')
    link.href = url
    // 后端已带 Content-Disposition；这里补 download 属性做兜底，
    // 并挂到 DOM 再点，避免部分浏览器忽略未挂载节点的 click()
    if (filename) link.download = filename
    link.rel = 'noopener'
    document.body.appendChild(link)
    link.click()
    link.remove()
  },
  prefetch: (urls: string[], text?: string, platform?: string) =>
    request<PrefetchResponse>('/api/v1/prefetch', {
      method: 'POST',
      body: JSON.stringify({
        urls,
        text: text || undefined,
        platform: platform || undefined,
      }),
    }),
  cancelPrefetch: (id: string) =>
    request<{ cancelled: boolean }>(`/api/v1/prefetch?id=${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  cancelAllPrefetch: (platform?: string) => {
    const q = new URLSearchParams({ scope: 'all' })
    if (platform) q.set('platform', platform)
    return request<{ cancelled: number }>(`/api/v1/prefetch?${q}`, { method: 'DELETE' })
  },
  clearQueue: (opts?: { mode?: 'finished' | 'prefetch' | 'all'; platform?: string }) => {
    const q = new URLSearchParams()
    q.set('mode', opts?.mode || 'finished')
    if (opts?.platform) q.set('platform', opts.platform)
    return request<{ cancelled: number; cleared: number }>(`/api/v1/queue?${q}`, {
      method: 'DELETE',
    })
  },
  getUpdate: (force?: boolean) =>
    request<UpdateStatus>(`/api/v1/update${force ? '?force=1' : ''}`),
  applyUpdate: () =>
    request<{ ok: boolean; message: string; from: string; to: string }>('/api/v1/update', {
      method: 'POST',
    }),
  cancelUpdate: () =>
    request<{ ok: boolean; message: string }>('/api/v1/update', { method: 'DELETE' }),
  restartService: () =>
    request<{ ok: boolean; message: string }>('/api/v1/system/restart', { method: 'POST' }),
}
