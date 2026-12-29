const TOKEN_KEY = 'emby_lite_token'
const DEVICE_KEY = 'emby_lite_device_id'

declare const __APP_VERSION__: string

/** Single source of truth for the client version sent to the server. */
export const APP_VERSION: string =
  typeof __APP_VERSION__ !== 'undefined' ? __APP_VERSION__ : '0.0.0'

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) || ''
}

export function setToken(token: string) {
  if (token) {
    localStorage.setItem(TOKEN_KEY, token)
  } else {
    localStorage.removeItem(TOKEN_KEY)
  }
}

export function getDeviceId(): string {
  let id = localStorage.getItem(DEVICE_KEY)
  if (!id) {
    id = 'web-' + Math.random().toString(36).slice(2) + Date.now().toString(36)
    localStorage.setItem(DEVICE_KEY, id)
  }
  return id
}

export async function apiFetch<T = any>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers || {})
  const token = getToken()
  if (token) {
    headers.set('X-Emby-Token', token)
  }
  headers.set(
    'X-Emby-Authorization',
    `MediaBrowser Client="Emby-Lite Web", Device="Browser", DeviceId="${getDeviceId()}", Version="${APP_VERSION}"`,
  )
  if (init.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }

  const res = await fetch(path, { ...init, headers })
  if (res.status === 204) {
    return undefined as T
  }
  const text = await res.text()
  let data: any = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    const msg = (data && (data.error || data.Message)) || `HTTP ${res.status}`
    const err = new Error(msg) as Error & { status?: number; reason?: string; pluginId?: string; body?: any }
    err.status = res.status
    err.body = data
    if (data && typeof data === 'object') {
      if (typeof data.reason === 'string') err.reason = data.reason
      if (typeof data.plugin_id === 'string') err.pluginId = data.plugin_id
    }
    throw err
  }
  return data as T
}

// Lightweight in-memory SWR cache so back-navigation & tab switches render instantaneously.
interface CacheEntry {
  data: any
  ts: number
}
const swrCache = new Map<string, CacheEntry>()
const inflight = new Map<string, Promise<any>>()

export function getCachedData<T = any>(key: string, maxAgeMs = 120000): T | undefined {
  const hit = swrCache.get(key)
  if (!hit) return undefined
  if (Date.now() - hit.ts > maxAgeMs) return undefined
  return hit.data as T
}

export function setCachedData(key: string, data: any) {
  if (swrCache.size > 160) {
    const oldestKey = swrCache.keys().next().value
    if (oldestKey) swrCache.delete(oldestKey)
  }
  swrCache.set(key, { data, ts: Date.now() })
}

export function invalidateApiCache(prefix?: string) {
  if (!prefix) {
    swrCache.clear()
    return
  }
  for (const k of swrCache.keys()) {
    if (k.startsWith(prefix)) {
      swrCache.delete(k)
    }
  }
}

export async function apiFetchCached<T = any>(
  path: string,
  options: { ttlMs?: number; force?: boolean; onUpdate?: (fresh: T) => void } = {},
): Promise<T> {
  const ttlMs = options.ttlMs ?? 30000
  const hit = swrCache.get(path)
  const now = Date.now()

  if (hit && !options.force) {
    if (now - hit.ts < ttlMs) {
      return hit.data as T
    }
    // Stale-while-revalidate: return stale immediately and refresh silently in background.
    if (!inflight.has(path)) {
      const bg = apiFetch<T>(path)
        .then((fresh) => {
          setCachedData(path, fresh)
          options.onUpdate?.(fresh)
          return fresh
        })
        .catch(() => hit.data as T)
        .finally(() => inflight.delete(path))
      inflight.set(path, bg)
    }
    return hit.data as T
  }

  if (inflight.has(path)) {
    return inflight.get(path) as Promise<T>
  }

  const req = apiFetch<T>(path)
    .then((fresh) => {
      setCachedData(path, fresh)
      return fresh
    })
    .finally(() => inflight.delete(path))
  inflight.set(path, req)
  return req
}

export function itemImageUrl(
  itemId: string,
  kind: 'Primary' | 'Backdrop' | 'Thumb' | 'Logo' | 'Banner' = 'Primary',
  tag?: string,
  maxWidth?: number,
): string {
  const params = new URLSearchParams()
  if (tag) params.set('tag', tag)
  if (maxWidth && maxWidth > 0) params.set('maxWidth', String(maxWidth))
  const token = getToken()
  if (token) params.set('api_key', token)
  return `/emby/Items/${encodeURIComponent(itemId)}/Images/${kind}?${params.toString()}`
}

// --- Phase 1–4 MediaInfoKeeper Integrated APIs ---

export const getNetProxyConfig = () => apiFetch('/api/admin/netproxy/config')
export const updateNetProxyConfig = (body: any) =>
  apiFetch('/api/admin/netproxy/config', { method: 'PUT', body: JSON.stringify(body) })
export const testNetProxy = (body?: any) =>
  apiFetch('/api/admin/netproxy/test', { method: 'POST', body: body ? JSON.stringify(body) : '{}' })

export const getMediaInfoConfig = () => apiFetch('/api/admin/mediainfo/config')
export const updateMediaInfoConfig = (body: any) =>
  apiFetch('/api/admin/mediainfo/config', { method: 'PUT', body: JSON.stringify(body) })
export const exportMediaInfo = (body?: any) =>
  apiFetch('/api/admin/mediainfo/export', { method: 'POST', body: JSON.stringify(body || {}) })
export const restoreMediaInfo = (body?: any) =>
  apiFetch('/api/admin/mediainfo/restore', { method: 'POST', body: JSON.stringify(body || {}) })
export const extractItemMediaInfo = (id: string, force = true) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}/mediainfo/extract`, {
    method: 'POST',
    body: JSON.stringify({ force }),
  })
export const deleteItemMediaInfoJSON = (id: string) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}/mediainfo/json`, { method: 'DELETE' })
export const diagnoseItemMediaInfo = (id: string) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}/mediainfo/diagnose`)
export const clearStrm302Cache = () => apiFetch('/api/admin/strm302/cache', { method: 'DELETE' })

export const getIntroSkipConfig = () => apiFetch('/api/admin/introskip/config')
export const updateIntroSkipConfig = (body: any) =>
  apiFetch('/api/admin/introskip/config', { method: 'PUT', body: JSON.stringify(body) })
export const scanIntroSkip = (body?: any) =>
  apiFetch('/api/admin/introskip/scan', { method: 'POST', body: JSON.stringify(body || {}) })
export const submitIntroSkipMarkers = (body?: any) =>
  apiFetch('/api/admin/introskip/submit', { method: 'POST', body: JSON.stringify(body || {}) })

export interface IntroMarkerQuery {
  q?: string
  scope?: string
  source?: string
  library_id?: string
  offset?: number
  limit?: number
}

/** Lists intro/credits markers with resolved series/episode names plus filters. */
export const listIntroMarkers = (query: IntroMarkerQuery = {}) => {
  const params = new URLSearchParams()
  if (query.q?.trim()) params.set('q', query.q.trim())
  if (query.scope && query.scope !== 'all') params.set('scope', query.scope)
  if (query.source && query.source !== 'all') params.set('source', query.source)
  if (query.library_id && query.library_id !== 'all') params.set('library_id', query.library_id)
  if (query.offset) params.set('offset', String(query.offset))
  if (query.limit) params.set('limit', String(query.limit))
  const qs = params.toString()
  return apiFetch(`/api/admin/intro-markers${qs ? `?${qs}` : ''}`)
}
/** Searches selectable marker targets by name, so no raw ID needs to be pasted. */
export const searchIntroMarkerTargets = (q: string, limit = 20) => {
  const params = new URLSearchParams({ q: q.trim(), limit: String(limit) })
  return apiFetch(`/api/admin/intro-markers/targets?${params.toString()}`)
}
export const getIntroMarkerSources = () => apiFetch('/api/admin/intro-markers/sources')
/** Lists the seasons a series really has, so the season picker offers real values. */
export const getIntroMarkerSeasons = (seriesId: string) => {
  const params = new URLSearchParams({ series_id: seriesId })
  return apiFetch(`/api/admin/intro-markers/seasons?${params.toString()}`)
}
export const upsertIntroMarker = (body: any) =>
  apiFetch('/api/admin/intro-markers', { method: 'PUT', body: JSON.stringify(body) })
export const deleteIntroMarker = (id: string) =>
  apiFetch(`/api/admin/intro-markers/${encodeURIComponent(id)}`, { method: 'DELETE' })

export const setItemIntroManual = (id: string, body: any) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}/intro/set`, { method: 'POST', body: JSON.stringify(body) })
export const clearItemIntro = (id: string, applySeason = false) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}/intro?apply_season=${applySeason ? 'true' : 'false'}`, {
    method: 'DELETE',
  })

export const getScraperEnhanceConfig = () => apiFetch('/api/admin/scraper/enhance')
export const updateScraperEnhanceConfig = (body: any) =>
  apiFetch('/api/admin/scraper/enhance', { method: 'PUT', body: JSON.stringify(body) })
export const getRecentRefreshConfig = () => apiFetch('/api/admin/scraper/recent-refresh/config')
export const updateRecentRefreshConfig = (body: any) =>
  apiFetch('/api/admin/scraper/recent-refresh/config', { method: 'PUT', body: JSON.stringify(body) })
export const runRecentMetadataRefresh = (body?: any) =>
  apiFetch('/api/admin/scraper/recent-refresh/run', { method: 'POST', body: body ? JSON.stringify(body) : '{}' })
export const scrapeSeriesEpisodes = (id: string) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}/scrape-episodes`, { method: 'POST' })
export const getItemMissingEpisodes = (id: string) =>
  apiFetch(`/api/web/items/${encodeURIComponent(id)}/missing-episodes`)

export const getEnhanceConfig = () => apiFetch('/api/admin/enhance/config')
export const updateEnhanceConfig = (body: any) =>
  apiFetch('/api/admin/enhance/config', { method: 'PUT', body: JSON.stringify(body) })
export const patchEnhanceConfig = (body: any) =>
  apiFetch('/api/admin/enhance/config', { method: 'PATCH', body: JSON.stringify(body) })
export const getLoggingConfig = () => apiFetch('/api/admin/logging/config')
export const updateLoggingConfig = (body: any) =>
  apiFetch('/api/admin/logging/config', { method: 'PUT', body: JSON.stringify(body) })
export const getLoggingEntries = (limit = 300, reverse?: boolean) => {
  const params = new URLSearchParams({ limit: String(limit) })
  if (typeof reverse === 'boolean') params.set('reverse', String(reverse))
  return apiFetch(`/api/admin/logging/entries?${params.toString()}`)
}
export const runDatabaseMaintenance = () => apiFetch('/api/admin/maintenance/run', { method: 'POST' })
export const deleteAdminItem = (id: string, deep = false) =>
  apiFetch(`/api/admin/items/${encodeURIComponent(id)}?deep=${deep ? 'true' : 'false'}`, { method: 'DELETE' })

// --- Web Player Danmaku APIs ---

export const getDanmakuConfig = () => apiFetch('/api/admin/danmaku/config')
export const updateDanmakuConfig = (body: any) =>
  apiFetch('/api/admin/danmaku/config', { method: 'PUT', body: JSON.stringify(body) })
export const testDanmakuConfig = (body?: any) =>
  apiFetch('/api/admin/danmaku/test', { method: 'POST', body: body ? JSON.stringify(body) : '{}' })
export const clearDanmakuCache = () => apiFetch('/api/admin/danmaku/cache/clear', { method: 'POST' })

export const getItemDanmaku = (itemId: string, opts?: { episodeId?: number; refresh?: boolean }) => {
  const params = new URLSearchParams()
  if (opts?.episodeId && opts.episodeId > 0) params.set('episode_id', String(opts.episodeId))
  if (opts?.refresh) params.set('refresh', 'true')
  const qs = params.toString()
  return apiFetch(`/api/web/danmaku/item/${encodeURIComponent(itemId)}${qs ? `?${qs}` : ''}`)
}

export const searchDanmaku = (keyword: string, episode?: string, mediaType?: string) => {
  const params = new URLSearchParams({ keyword: keyword.trim() })
  if (episode) params.set('episode', episode)
  if (mediaType) params.set('type', mediaType)
  return apiFetch(`/api/web/danmaku/search?${params.toString()}`)
}

export const getDanmakuBangumi = (animeId: number) =>
  apiFetch(`/api/web/danmaku/bangumi/${encodeURIComponent(String(animeId))}`)

export const saveDanmakuBinding = (itemId: string, body: any) =>
  apiFetch(`/api/web/danmaku/binding/${encodeURIComponent(itemId)}`, {
    method: 'PUT',
    body: JSON.stringify(body),
  })

export const deleteDanmakuBinding = (itemId: string, clearSeason = true) =>
  apiFetch(
    `/api/web/danmaku/binding/${encodeURIComponent(itemId)}?clear_season=${clearSeason ? 'true' : 'false'}`,
    { method: 'DELETE' },
  )


// --- Plugin Manager APIs ---

export interface PluginInfo {
  id: string
  name: string
  description: string
  version: string
  category: string
  built_in: boolean
  config_setting_key?: string
  order?: number
  capabilities?: string[]
  enabled: boolean
  status: string
  enabled_key?: string
  self_managed?: boolean
}

export interface PluginListResponse {
  plugins: PluginInfo[]
  total: number
}

export interface PluginToggleResponse {
  plugin: PluginInfo
  warning?: string
  cache_invalidation_pending?: boolean
}

export interface EnabledPluginsResponse {
  enabled: string[]
}

export const getPlugins = () => apiFetch<PluginListResponse>('/api/admin/plugins')

export const getPlugin = (id: string) => apiFetch<PluginInfo>(`/api/admin/plugins/${encodeURIComponent(id)}`)

export const setPluginEnabled = (id: string, enabled: boolean) =>
  apiFetch<PluginInfo | PluginToggleResponse>(`/api/admin/plugins/${encodeURIComponent(id)}/enabled`, {
    method: 'PUT',
    body: JSON.stringify({ enabled }),
  })

export const getEnabledPlugins = () => apiFetch<EnabledPluginsResponse>('/api/web/plugins/enabled')

/** Normalizes the two success shapes of PUT /enabled (plain Info or committed-warning envelope). */
export function unwrapPluginToggle(res: PluginInfo | PluginToggleResponse): PluginToggleResponse {
  if (res && typeof res === 'object' && 'plugin' in res) return res as PluginToggleResponse
  return { plugin: res as PluginInfo }
}

/** True when the request was rejected because the owning plugin is switched off. */
export function isPluginDisabledError(e: unknown): boolean {
  const err = e as { status?: number; reason?: string; message?: string } | null
  if (!err) return false
  if (err.reason === 'plugin_disabled') return true
  return err.status === 503 && typeof err.message === 'string' && err.message.includes('plugin disabled')
}
