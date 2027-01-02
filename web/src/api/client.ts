export const TOKEN_STORAGE_KEY = 'emby_lite_token'
const TOKEN_KEY = TOKEN_STORAGE_KEY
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

interface CacheEntry {
  path: string
  data: any
  ts: number
}

interface FlightCall {
  path: string
  key: string
  epoch: number
  identity: ApiIdentity
  resourceRev: number
  controller: AbortController
  promise: Promise<any>
  refs: number
  background: boolean
  settled: boolean
  aborted: boolean
  skipCacheWrite?: boolean
  startedAt: number
  timer?: ReturnType<typeof setTimeout>
  timedOut?: boolean
}

export interface ApiIdentity {
  epoch: number
  userId: string
  token: string
}

export interface ResourceInvalidationDetail {
  prefixes: string[]
  revision: number
}

export interface SessionRejectionDetail {
  status: number
  identity: ApiIdentity
  path: string
  message: string
  kind: 'unauthorized' | 'forbidden' | 'identity_drift'
}

const swrCache = new Map<string, CacheEntry>()
const inflight = new Map<string, FlightCall>()
let sessionEpoch = 0
let sessionUserId = ''
let sessionToken = typeof localStorage !== 'undefined' ? localStorage.getItem(TOKEN_KEY) || '' : ''
// True while a storage-level identity drift has been detected and locked
// pending a single controlled re-confirmation; see identityDriftGuard.
let identityLocked = false
let resourceRevision = 0
const invalidationLog: Array<{ rev: number; prefix: string }> = []
const pendingInvalidationPrefixes = new Set<string>()
let invalidationScheduled = false
const resourceListeners = new Set<(detail: ResourceInvalidationDetail) => void>()
const rejectionListeners = new Set<(detail: SessionRejectionDetail) => void>()
const FLIGHT_TIMEOUT_MS = 30000
const DEFAULT_FETCH_TIMEOUT_MS = 30000
const MAX_CACHE_ENTRIES = 160
const MAX_INFLIGHT_ENTRIES = 160

export interface ApiError extends Error {
  status?: number
  reason?: string
  pluginId?: string
  body?: any
  isNetwork?: boolean
  isAuth?: boolean
  isAbort?: boolean
  isTimeout?: boolean
}

export function createAbortError(message = '请求已取消'): Error {
  const err = new Error(message)
  err.name = 'AbortError'
  ;(err as ApiError).isAbort = true
  return err
}

// A timeout is deliberately NOT an AbortError: isAbortError(e) must return
// false for it so callers that swallow user/session-initiated cancellations
// (isAbortError(e) -> return, no error shown) fall through to their normal
// error handling for a timeout instead -- exiting loading state and
// offering a retry, the same as any other recoverable failure.
export function createTimeoutError(message = '请求超时，请检查网络后重试'): Error {
  const err = new Error(message) as ApiError
  err.name = 'TimeoutError'
  err.isTimeout = true
  err.isAbort = false
  return err
}

export function isAbortError(err: unknown): boolean {
  if (!err) return false
  const e = err as ApiError
  return e.isAbort === true || e.name === 'AbortError'
}

export function isTimeoutError(err: unknown): boolean {
  if (!err) return false
  return (err as ApiError).isTimeout === true
}

export function isAuthRejectedError(err: unknown): boolean {
  if (!err) return false
  const e = err as ApiError
  return e.isAuth === true || e.status === 401 || e.status === 403
}

export function isForbiddenError(err: unknown): boolean {
  if (!err) return false
  return (err as ApiError).status === 403
}

export function isUnauthorizedError(err: unknown): boolean {
  if (!err) return false
  return (err as ApiError).status === 401
}

export function isNetworkError(err: unknown): boolean {
  if (!err || isAbortError(err)) return false
  const e = err as ApiError
  if (e.isNetwork === true) return true
  return e.status === undefined && e instanceof TypeError
}

export function getApiSessionEpoch(): number {
  return sessionEpoch
}

export function getApiSessionUserId(): string {
  return sessionUserId
}

export function getResourceRevision(): number {
  return resourceRevision
}

export function getPathResourceRevision(path: string): number {
  let rev = 0
  for (const entry of invalidationLog) {
    if (entry.rev > rev && (entry.prefix === '' || path.startsWith(entry.prefix))) rev = entry.rev
  }
  return rev
}

// Identity snapshots are a single authenticated-commit tuple: epoch and
// userId come from the last syncApiSessionIdentity() call, and the token is
// that SAME call's verified token (sessionToken) -- never a live getToken()
// read, which can drift ahead of sessionUserId/epoch in the gap between a
// storage change and the sync that catches up to it.
export function captureApiIdentity(): ApiIdentity {
  return { epoch: sessionEpoch, userId: sessionUserId, token: sessionToken }
}

export function isIdentityCurrent(identity: ApiIdentity | null | undefined): boolean {
  if (!identity) return false
  // Require agreement on all four: the recorded session state, AND the live
  // storage value still matching the verified token. If storage has
  // silently diverged from sessionToken (a sync hasn't caught up yet), this
  // must report "not current" rather than trusting a live-drifted read.
  return (
    identity.epoch === sessionEpoch &&
    identity.userId === sessionUserId &&
    identity.token === sessionToken &&
    identity.token === getToken()
  )
}


// Pre-request/pre-cache-read identity guard: returns true if identity is
// still current. If storage has drifted ahead of the bound session (a
// token swap landed without syncApiSessionIdentity having caught up yet --
// e.g. another tab's login/logout, or a test harness writing storage
// directly), this resyncs the session to the live value immediately so the
// NEXT call succeeds normally, and returns false so the CALLER rejects
// this particular operation outright: no stale cached value returned, no
// join of an in-flight call started under the old identity, and no fetch
// sent under a stale credential.
function identityDriftGuard(identity: ApiIdentity): boolean {
  if (identityLocked) return false
  if (isIdentityCurrent(identity)) return true
  // Storage has drifted ahead of the bound session (a token swap landed
  // without syncApiSessionIdentity having caught up yet -- e.g. another
  // tab's login/logout, or a test harness writing storage directly).
  // Lock the API layer into a pending-confirmation state instead of
  // re-binding to whatever the new live token happens to be: re-binding
  // here would let the very next captured identity tuple pass
  // isIdentityCurrent and send a PRIVATE request under a credential Me has
  // never verified. Nothing unlocks this but an explicit, controlled
  // syncApiSessionIdentity(userId, verifiedToken) call made after Me
  // actually succeeds (confirmIdentityAfterAuth/retryIdentityConfirmation).
  identityLocked = true
  sessionUserId = ''
  sessionToken = ''
  resetApiSessionState()
  publishSessionRejection({
    status: 0,
    identity,
    path: '',
    message: '检测到登录凭据变更，请重新确认登录身份。',
    kind: 'identity_drift',
  })
  return false
}

export function onResourceInvalidated(handler: (detail: ResourceInvalidationDetail) => void): () => void {
  resourceListeners.add(handler)
  return () => {
    resourceListeners.delete(handler)
  }
}

export function onSessionRejected(handler: (detail: SessionRejectionDetail) => void): () => void {
  rejectionListeners.add(handler)
  return () => {
    rejectionListeners.delete(handler)
  }
}

function pathInvalidatedSince(path: string, sinceRev: number): boolean {
  for (const entry of invalidationLog) {
    if (entry.rev > sinceRev && (entry.prefix === '' || path.startsWith(entry.prefix))) return true
  }
  return false
}

/**
 * Prefix overlap test for resource-invalidation matching: either the
 * invalidated prefix is an ancestor of (or equal to) the resource's own
 * category prefix (e.g. a broad "/emby/" invalidation covering the
 * narrower "/emby/Items" category), or the resource prefix is an ancestor
 * of the invalidated prefix (e.g. a specific "/emby/Items/abc" invalidation
 * covering the "/emby/Items" category). An empty prefix means everything.
 */
export function prefixOverlaps(invalidatedPrefix: string, resourcePrefix: string): boolean {
  if (!invalidatedPrefix || !resourcePrefix) return true
  return resourcePrefix.startsWith(invalidatedPrefix) || invalidatedPrefix.startsWith(resourcePrefix)
}

function recordInvalidation(prefix: string) {
  resourceRevision += 1
  invalidationLog.push({ rev: resourceRevision, prefix })
  if (invalidationLog.length > 200) invalidationLog.splice(0, 100)
}

function scheduleResourceInvalidationEvent(prefix: string) {
  if (prefix) pendingInvalidationPrefixes.add(prefix)
  else pendingInvalidationPrefixes.add('')
  if (invalidationScheduled) return
  invalidationScheduled = true
  Promise.resolve().then(() => {
    invalidationScheduled = false
    const prefixes = Array.from(pendingInvalidationPrefixes)
    pendingInvalidationPrefixes.clear()
    const detail: ResourceInvalidationDetail = { prefixes, revision: resourceRevision }
    for (const handler of Array.from(resourceListeners)) {
      try {
        handler(detail)
      } catch {
        // listener errors must not break cache invalidation
      }
    }
    if (typeof window !== 'undefined' && typeof CustomEvent !== 'undefined') {
      window.dispatchEvent(new CustomEvent('emby-lite:resource-invalidated', { detail }))
    }
  })
}

function publishSessionRejection(detail: SessionRejectionDetail) {
  for (const handler of Array.from(rejectionListeners)) {
    try {
      handler(detail)
    } catch {
      // ignore listener failures
    }
  }
  if (typeof window !== 'undefined' && typeof CustomEvent !== 'undefined') {
    window.dispatchEvent(new CustomEvent('emby-lite:session-rejected', { detail }))
  }
}

function abortFlight(call: FlightCall, reason: string) {
  if (call.aborted) return
  call.aborted = true
  if (reason === 'timeout') call.timedOut = true
  if (call.timer !== undefined) {
    clearTimeout(call.timer)
    call.timer = undefined
  }
  const current = inflight.get(call.key)
  if (current === call) inflight.delete(call.key)
  try {
    call.controller.abort()
  } catch {
    // ignore abort failures
  }
}

function abortAllApiFlights() {
  for (const call of inflight.values()) {
    abortFlight(call, 'session-reset')
  }
  inflight.clear()
}

export function resetApiSessionState() {
  sessionEpoch += 1
  recordInvalidation('')
  abortAllApiFlights()
  swrCache.clear()
}

export function syncApiSessionIdentity(
  userId?: string | null,
  options: { force?: boolean; token?: string } = {},
) {
  const next = userId ? String(userId) : ''
  const token = options.token !== undefined ? options.token : getToken()
  if (!options.force && !identityLocked && next === sessionUserId && token === sessionToken) return
  // Only a verified, non-empty user identity unlocks the pending-confirmation
  // state. Empty userId (handleExternalToken / pre-Me setup/login) keeps the
  // API locked so private fetches/cache hits are rejected until Me succeeds or
  // login returns a verified user.
  identityLocked = next === ''
  sessionUserId = next
  sessionToken = token
  resetApiSessionState()
}

function scopeCacheKey(path: string): string {
  return `${sessionEpoch}|${sessionUserId}|${path}`
}

function waitWithSignal<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return promise
  if (signal.aborted) return Promise.reject(createAbortError())
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => {
      cleanup()
      reject(createAbortError())
    }
    const cleanup = () => signal.removeEventListener('abort', onAbort)
    signal.addEventListener('abort', onAbort, { once: true })
    promise.then(
      (value) => {
        cleanup()
        resolve(value)
      },
      (err) => {
        cleanup()
        reject(err)
      },
    )
  })
}

function normalizedAuthPathname(path: string): string {
  try {
    const url = new URL(path, 'http://emby-lite.internal')
    if (url.origin !== 'http://emby-lite.internal') return ''
    return url.pathname
  } catch {
    return ''
  }
}

// Exact same-origin pathname + method allowlist, used ONLY to suppress session
// rejection events for the controlled auth endpoints. It never matches query
// strings or sub-paths and is NOT used to authorize pending-identity fetches.
function isSessionAuthEndpoint(path: string, method?: string): boolean {
  const pathname = normalizedAuthPathname(path)
  if (!pathname) return false
  const m = (method || 'GET').toUpperCase()
  switch (pathname) {
    case '/api/web/bootstrap':
      return m === 'GET'
    case '/api/web/setup':
      return m === 'POST'
    case '/emby/Users/AuthenticateByName':
      return m === 'POST'
    case '/emby/Users/Me':
      return m === 'GET'
    case '/emby/Sessions/Logout':
      return m === 'POST'
    default:
      return false
  }
}

interface ApiFetchInternalOptions {
  tokenOverride?: string
  skipIdentityCheck?: boolean
  allowPendingIdentity?: boolean
  skipRejection?: boolean
}

async function apiFetchInternal<T = any>(
  path: string,
  init: RequestInit = {},
  options: ApiFetchInternalOptions = {},
): Promise<T> {
  const identity = captureApiIdentity()
  if (!options.skipIdentityCheck) {
    if (identityLocked) {
      // Pending identity confirmation: ONLY the explicit internal controlled
      // channel (apiFetchSessionAuth, called exclusively by stores/auth.ts)
      // may issue bootstrap/setup/login/Me requests. Ordinary apiFetch calls
      // are rejected before any fetch, regardless of path or query content.
      if (options.allowPendingIdentity !== true) throw createAbortError('会话已切换')
    } else if (!identityDriftGuard(identity)) {
      throw createAbortError('会话已切换')
    }
  }
  const token = options.tokenOverride !== undefined ? options.tokenOverride : identity.token
  const headers = new Headers(init.headers || {})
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

  // Give every plain request (no in-flight dedup/timeout wrapper of its
  // own) a recoverable default timeout: without this, a request with no
  // caller-supplied signal -- or one that simply never settles -- hangs
  // forever with no way for the UI to exit loading state. The timeout's
  // own AbortController is combined with, not substituted for, any
  // caller-supplied signal, so an explicit caller cancellation still
  // surfaces as a plain AbortError while OUR timeout firing is tagged and
  // converted to a distinct TimeoutError below.
  const externalSignal = init.signal
  const timeoutController = new AbortController()
  let timedOut = false
  const timer = setTimeout(() => {
    timedOut = true
    timeoutController.abort()
  }, DEFAULT_FETCH_TIMEOUT_MS)
  const onExternalAbort = () => timeoutController.abort()
  if (externalSignal) {
    if (externalSignal.aborted) timeoutController.abort()
    else externalSignal.addEventListener('abort', onExternalAbort)
  }

  let res: Response
  let text = ''
  try {
    res = await fetch(path, { ...init, headers, signal: timeoutController.signal })
    if (res.status !== 204) {
      // Reading the body is part of the SAME timeout/abort-protected operation
      // as the fetch call itself: a response whose headers arrived promptly
      // but whose body then stalls must still be caught by our timeout (or by
      // an external caller cancellation) instead of hanging forever, because
      // clearing the timer / unbinding the external signal happened here,
      // before the body was even read.
      text = await res.text()
    }
  } catch (cause: any) {
    if (timedOut) {
      throw createTimeoutError()
    }
    if (isAbortError(cause) || externalSignal?.aborted) {
      throw isAbortError(cause) ? cause : createAbortError()
    }
    if (!options.skipIdentityCheck && !isIdentityCurrent(identity)) {
      throw createAbortError('会话已切换')
    }
    const err = new Error('网络连接失败，请检查服务器是否可访问。') as ApiError
    err.isNetwork = true
    err.cause = cause
    throw err
  } finally {
    clearTimeout(timer)
    if (externalSignal) externalSignal.removeEventListener('abort', onExternalAbort)
  }
  if (!options.skipIdentityCheck && !isIdentityCurrent(identity)) {
    throw createAbortError('会话已切换')
  }
  // 204 is still an operation outcome: keep it behind the same post-response
  // identity check so an old session's success never resolves into a new one.
  if (res.status === 204) return undefined as T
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
    const err = new Error(msg) as ApiError
    err.status = res.status
    err.body = data
    err.isAuth = res.status === 401 || res.status === 403
    if (data && typeof data === 'object') {
      if (typeof data.reason === 'string') err.reason = data.reason
      if (typeof data.plugin_id === 'string') err.pluginId = data.plugin_id
    }
    if (
      err.isAuth &&
      !options.skipRejection &&
      !isSessionAuthEndpoint(path, init.method) &&
      isIdentityCurrent(identity)
    ) {
      publishSessionRejection({
        status: res.status,
        identity,
        path,
        message: msg,
        kind: res.status === 401 ? 'unauthorized' : 'forbidden',
      })
    }
    throw err
  }
  return data as T
}

export async function apiFetch<T = any>(path: string, init: RequestInit = {}): Promise<T> {
  return apiFetchInternal<T>(path, init)
}

/**
 * Explicit internal controlled channel for the handful of session-auth calls
 * made by stores/auth.ts (bootstrap/setup/login/Me). Ordinary apiFetch callers
 * never get pending-identity access, even if their URL contains /Users/Me etc.
 */
export async function apiFetchSessionAuth<T = any>(path: string, init: RequestInit = {}): Promise<T> {
  if (!isSessionAuthEndpoint(path, init.method)) throw createAbortError('会话已切换')
  return apiFetchInternal<T>(path, init, { allowPendingIdentity: true })
}

/** Performs a request with an explicit token snapshot (used to close an old session). */
export async function apiFetchWithTokenSnapshot<T = any>(
  path: string,
  token: string,
  init: RequestInit = {},
): Promise<T> {
  return apiFetchInternal<T>(path, init, {
    tokenOverride: token,
    skipIdentityCheck: true,
    skipRejection: true,
  })
}

export function getCachedData<T = any>(key: string, maxAgeMs = 120000): T | undefined {
  if (!identityDriftGuard(captureApiIdentity())) return undefined
  const scoped = scopeCacheKey(key)
  const hit = swrCache.get(scoped)
  if (!hit || hit.path !== key) return undefined
  if (Date.now() - hit.ts > maxAgeMs) {
    swrCache.delete(scoped)
    return undefined
  }
  return hit.data as T
}

export function setCachedData(key: string, data: any) {
  const scoped = scopeCacheKey(key)
  if (swrCache.has(scoped)) swrCache.delete(scoped)
  if (swrCache.size >= MAX_CACHE_ENTRIES) {
    const oldestKey = swrCache.keys().next().value
    if (oldestKey !== undefined) swrCache.delete(oldestKey)
  }
  swrCache.set(scoped, { path: key, data, ts: Date.now() })
}

/**
 * Invalidate cache entries and in-flight requests for a path prefix.
 * Identity changes are handled exclusively by session epoch rotation.
 * A single coalesced resource-invalidation event is dispatched per tick.
 */
function evictCacheEntries(norm: string) {
  recordInvalidation(norm)
  if (norm) {
    for (const [key, entry] of Array.from(swrCache.entries())) {
      if (entry.path.startsWith(norm)) swrCache.delete(key)
    }
    for (const call of Array.from(inflight.values())) {
      if (call.path.startsWith(norm)) abortFlight(call, 'invalidated')
    }
  } else {
    swrCache.clear()
    abortAllApiFlights()
  }
}

/**
 * Silently evict cache entries and in-flight requests for a path prefix
 * WITHOUT notifying resource-invalidation listeners (which unconditionally
 * reload their data). Used for a 403 rejection: the cached/in-flight data
 * for that scope is no longer trustworthy and must not be served again,
 * but re-fetching it automatically would just reproduce the same 403 in a
 * loop -- only a permission change or an explicit user-initiated retry
 * should ever re-request it.
 */
export function evictApiCache(prefix?: string) {
  evictCacheEntries(prefix || '')
}

/**
 * Evict stored SWR cache entries for a path prefix WITHOUT aborting active
 * foreground in-flight requests or notifying invalidation listeners. Background
 * refreshes are aborted, and active foreground flights are flagged to skip
 * writing their potentially-stale payload into swrCache so UI navigation never
 * gets blanked out by a late background write (e.g. a playback heartbeat).
 */
export function evictCachedData(prefix?: string) {
  const norm = prefix || ''
  if (norm) {
    for (const [key, entry] of Array.from(swrCache.entries())) {
      if (entry.path.startsWith(norm)) swrCache.delete(key)
    }
    for (const call of Array.from(inflight.values())) {
      if (!call.path.startsWith(norm)) continue
      if (call.background) {
        abortFlight(call, 'evicted-cache')
      } else {
        call.skipCacheWrite = true
      }
    }
  } else {
    swrCache.clear()
    for (const call of Array.from(inflight.values())) {
      if (call.background) {
        abortFlight(call, 'evicted-cache')
      } else {
        call.skipCacheWrite = true
      }
    }
  }
}


// Evict a single cache entry (and its matching in-flight call) by EXACT
// path, never by prefix. A prefix eviction would also sweep up a sibling
// entry whose query string happens to literally start with the same base
// path -- e.g. every /api/web/home?sections=... variant starts with the
// literal string "/api/web/home", so evicting that as a prefix would also
// abort an unrelated, still-healthy in-flight section request.
export function evictApiCacheExact(path: string) {
  const key = scopeCacheKey(path)
  if (swrCache.has(key)) swrCache.delete(key)
  const call = inflight.get(key)
  if (call) abortFlight(call, 'invalidated')
}

export function invalidateApiCache(prefix?: string) {
  const norm = prefix || ''
  evictCacheEntries(norm)
  scheduleResourceInvalidationEvent(norm)
}

function cleanupFlight(call: FlightCall) {
  call.settled = true
  if (call.timer !== undefined) {
    clearTimeout(call.timer)
    call.timer = undefined
  }
  const current = inflight.get(call.key)
  if (current === call) inflight.delete(call.key)
}

function startFlight(path: string, identity: ApiIdentity, options: { background: boolean }): FlightCall {
  const key = scopeCacheKey(path)
  const startedRev = resourceRevision
  const controller = new AbortController()
  const call: FlightCall = {
    path,
    key,
    epoch: identity.epoch,
    identity,
    resourceRev: startedRev,
    controller,
    promise: Promise.resolve(),
    refs: 0,
    background: options.background,
    settled: false,
    aborted: false,
    startedAt: Date.now(),
  }
  const promise = (async () => {
    try {
      const fresh = await apiFetch(path, { signal: controller.signal })
      if (
        call.aborted ||
        inflight.get(call.key) !== call ||
        !isIdentityCurrent(identity) ||
        pathInvalidatedSince(path, startedRev)
      ) {
        throw createAbortError('响应已过期')
      }
      if (!call.skipCacheWrite) {
        setCachedData(path, fresh)
      }
      return fresh
    } catch (err) {
      if (call.timedOut && isAbortError(err)) {
        throw createTimeoutError()
      }
      throw err
    } finally {
      cleanupFlight(call)
    }
  })()
  call.promise = promise
  call.timer = setTimeout(() => {
    abortFlight(call, 'timeout')
  }, FLIGHT_TIMEOUT_MS)
  inflight.set(key, call)
  if (inflight.size > MAX_INFLIGHT_ENTRIES) {
    for (const other of Array.from(inflight.values())) {
      if (inflight.size <= MAX_INFLIGHT_ENTRIES) break
      if (other !== call) abortFlight(other, 'evicted')
    }
  }
  if (options.background) {
    promise.catch(() => {})
  }
  return call
}

function acquireFlight(path: string, identity: ApiIdentity, force: boolean): FlightCall {
  if (!identityDriftGuard(identity)) {
    throw createAbortError('会话已切换')
  }
  const key = scopeCacheKey(path)
  let call = inflight.get(key)
  if (call && call.epoch !== identity.epoch) {
    abortFlight(call, 'epoch')
    call = undefined
  }
  if (call && !call.settled) {
    const expired = Date.now() - call.startedAt >= FLIGHT_TIMEOUT_MS
    // force means the caller wants a fresh fetch now (e.g. a user-initiated
    // retry); it must never just join a still-pending foreground request,
    // which could be the very request the user is trying to retry past.
    const replaced = force || call.background || call.aborted || expired
    const invalid = pathInvalidatedSince(path, call.resourceRev)
    if (replaced || invalid) {
      abortFlight(call, 'replace')
      call = undefined
    }
  } else if (call) {
    call = undefined
  }
  if (!call) {
    call = startFlight(path, identity, { background: false })
  }
  return call
}

function addSubscriber(call: FlightCall) {
  call.refs += 1
}

function releaseSubscriber(call: FlightCall) {
  call.refs = Math.max(0, call.refs - 1)
  if (call.refs === 0 && !call.background && !call.settled && !call.aborted) {
    abortFlight(call, 'no-subscribers')
  }
}

export interface ApiFetchCachedOptions<T = any> {
  ttlMs?: number
  hardTtlMs?: number
  force?: boolean
  onUpdate?: (fresh: T) => void
  onError?: (err: unknown) => void
  signal?: AbortSignal
}

export async function apiFetchCached<T = any>(
  path: string,
  options: ApiFetchCachedOptions<T> = {},
): Promise<T> {
  const ttlMs = options.ttlMs ?? 30000
  const hardTtlMs = options.hardTtlMs ?? Math.max(ttlMs * 4, 120000)
  const signal = options.signal
  if (signal?.aborted) throw createAbortError()
  const identity = captureApiIdentity()
  if (!identityDriftGuard(identity)) throw createAbortError('会话已切换')
  const key = scopeCacheKey(path)
  const now = Date.now()
  let hit = swrCache.get(key)
  if (hit && hit.path === path && now - hit.ts >= hardTtlMs) {
    swrCache.delete(key)
    hit = undefined
  }

  if (hit && hit.path === path && !options.force) {
    if (now - hit.ts < ttlMs) {
      return hit.data as T
    }
    // Stale-while-revalidate: return stale immediately and refresh in background.
    const resRevAtStart = resourceRevision
    let call = inflight.get(key)
    if (call && pathInvalidatedSince(path, call.resourceRev)) {
      abortFlight(call, 'invalidated')
      call = undefined
    }
    if (!call || call.settled) {
      call = startFlight(path, identity, { background: true })
    }
    call.promise
      .then((fresh) => {
        if (!isIdentityCurrent(identity) || pathInvalidatedSince(path, resRevAtStart) || signal?.aborted) {
          return
        }
        options.onUpdate?.(fresh as T)
      })
      .catch((err) => {
        if (isAbortError(err) || !isIdentityCurrent(identity) || pathInvalidatedSince(path, resRevAtStart)) {
          return
        }
        if (options.onError) options.onError(err)
        else console.warn('apiFetchCached background refresh failed', path, err)
      })
    return hit.data as T
  }

  const call = acquireFlight(path, identity, Boolean(options.force))
  addSubscriber(call)
  try {
    return (await waitWithSignal(call.promise, signal)) as T
  } finally {
    releaseSubscriber(call)
  }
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
