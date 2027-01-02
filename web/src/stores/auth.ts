import { defineStore } from 'pinia'
import {
  apiFetchSessionAuth,
  apiFetchWithTokenSnapshot,
  getToken,
  isForbiddenError,
  isUnauthorizedError,
  resetApiSessionState,
  setToken,
  syncApiSessionIdentity,
} from '../api/client'
import { useAdminPluginsStore } from './adminPlugins'
import { useAdminUiStore } from './adminUi'
import { useLibraryViewsStore } from './libraryViews'

export interface EmbyUser {
  Id: string
  Name: string
  Policy?: {
    IsAdministrator?: boolean
    EnableContentDownloading?: boolean
  }
}

let authOpSeq = 0
let bootstrapPromise: Promise<void> | null = null

export const useAuthStore = defineStore('auth', {
  state: () => ({
    initialized: false as boolean,
    bootstrapped: false as boolean,
    bootstrapLoading: false as boolean,
    serverName: 'Emby-Lite',
    user: null as EmbyUser | null,
    token: getToken(),
    bootstrapError: '',
    identityGen: 0,
  }),
  getters: {
    isAuthenticated: (s) => Boolean(s.token && s.user),
    isAdmin: (s) => Boolean(s.user?.Policy?.IsAdministrator),
  },
  actions: {
    isOpCurrent(opId: number, expectedToken: string): boolean {
      return opId === authOpSeq && this.token === expectedToken && getToken() === expectedToken
    },
    isIdentityNoLongerCurrent(opId: number, tokenAtStart: string): boolean {
      return opId !== authOpSeq || getToken() !== tokenAtStart
    },
    async bootstrap(force = false): Promise<void> {
      if (!force && this.bootstrapped) return
      if (bootstrapPromise) return bootstrapPromise
      const targetToken = getToken()
      this.token = targetToken
      this.bootstrapError = ''
      this.bootstrapLoading = true
      const opId = ++authOpSeq
      const run = (async () => {
        try {
          // When a stored token is already present, fire /api/web/bootstrap and
          // /emby/Users/Me concurrently to eliminate one full network RTT on
          // every page load while preserving exact uninitialized/error semantics.
          const bootstrapReq = apiFetchSessionAuth<{ initialized: boolean; server_name: string }>(
            '/api/web/bootstrap',
          )
          const meReq = targetToken
            ? apiFetchSessionAuth<EmbyUser>('/emby/Users/Me').then(
                (value) => ({ ok: true as const, value }),
                (error) => ({ ok: false as const, error }),
              )
            : null
          const data = await bootstrapReq
          if (!this.isOpCurrent(opId, targetToken)) return
          this.initialized = Boolean(data?.initialized)
          this.serverName = data?.server_name || 'Emby-Lite'
          if (this.initialized && meReq) {
            const meRes = await meReq
            if (!this.isOpCurrent(opId, targetToken)) return
            if (meRes.ok) {
              this.user = meRes.value
              syncApiSessionIdentity(meRes.value?.Id, { token: targetToken, force: true })
              this.identityGen += 1
            } else {
              const e: any = meRes.error
              if (isUnauthorizedError(e) || isForbiddenError(e)) {
                this.clearAuth()
                if (isForbiddenError(e)) {
                  this.bootstrapError = e?.message || '当前账号无权访问'
                }
                return
              }
              this.user = null
              syncApiSessionIdentity('', { token: targetToken, force: true })
              this.bootstrapError = e?.message || '身份校验暂时失败，请检查网络后重试。'
            }
          } else {
            this.user = null
            syncApiSessionIdentity('', { token: targetToken, force: true })
          }
          if (!this.isOpCurrent(opId, targetToken)) return
          this.bootstrapped = true
        } catch (e: any) {
          if (!this.isOpCurrent(opId, targetToken)) return
          this.bootstrapped = false
          this.bootstrapError = e?.message || '初始化失败，请检查网络后重试。'
        } finally {
          if (opId === authOpSeq) {
            this.bootstrapLoading = false
            bootstrapPromise = null
          }
        }
      })()
      bootstrapPromise = run
      return run
    },
    async setup(username: string, password: string, serverName: string) {
      const tokenAtStart = getToken()
      const opId = ++authOpSeq
      bootstrapPromise = null
      const res = await apiFetchSessionAuth<{ access_token: string }>('/api/web/setup', {
        method: 'POST',
        body: JSON.stringify({ username, password, server_name: serverName }),
      })
      // Validate against the pre-submit snapshot: this request itself must not
      // have been superseded by a concurrent identity operation while in flight.
      if (this.isIdentityNoLongerCurrent(opId, tokenAtStart)) {
        throw new Error('初始化请求已被新的身份操作取代')
      }
      const newToken = res.access_token
      setToken(newToken)
      this.token = newToken
      this.initialized = true
      this.bootstrapped = true
      if (serverName) this.serverName = serverName
      await this.confirmIdentityAfterAuth(opId, newToken)
    },
    /**
     * Confirms a freshly-established identity (setup/login) by fetching Me
     * and committing it. Split out so a transient Me failure after setup can
     * be retried via retryIdentityConfirmation() without resubmitting
     * /api/web/setup and recreating the admin account.
     */
    async confirmIdentityAfterAuth(opId: number, newToken: string): Promise<void> {
      // Rotate to a pending, no-user-confirmed session and explicitly bind
      // the token this op just established BEFORE requesting Me. Without
      // this, the API client's internal sessionToken binding (separate from
      // storage/this.token) still reflects whatever identity was current
      // before setup/login -- often none -- so Me would go out with a stale
      // or missing X-Emby-Token header even though storage already has the
      // new token, and the post-fetch identity check (which compares the
      // pre-fetch captured identity against live storage) would then see a
      // mismatch and throw a spurious AbortError.
      syncApiSessionIdentity('', { force: true, token: newToken })
      let me: EmbyUser
      try {
        me = await apiFetchSessionAuth<EmbyUser>('/emby/Users/Me')
      } catch (e) {
        // From here on, validate against the NEW token this op just
        // established -- not the pre-submit snapshot, which a normal
        // empty->non-empty first install would always appear to differ from.
        if (!this.isOpCurrent(opId, newToken)) {
          throw new Error('初始化请求已被新的身份操作取代', { cause: e })
        }
        throw e
      }
      if (!this.isOpCurrent(opId, newToken)) {
        throw new Error('初始化请求已被新的身份操作取代')
      }
      this.user = me
      this.initialized = true
      this.bootstrapped = true
      this.bootstrapError = ''
      this.identityGen += 1
      syncApiSessionIdentity(me?.Id, { token: newToken, force: true })
      useAdminPluginsStore().reset()
      useAdminUiStore().reset()
      useLibraryViewsStore().reset()
    },
    /** Retries only the identity confirmation after setup/login already
     *  stored a token; never resubmits account creation or credentials. */
    async retryIdentityConfirmation(): Promise<void> {
      const token = getToken()
      if (!token) throw new Error('没有可用的登录凭据，请重新完成初始化或登录。')
      const opId = ++authOpSeq
      bootstrapPromise = null
      try {
        await this.confirmIdentityAfterAuth(opId, token)
      } catch (e: any) {
        // A definitive 401/403 means the pending credential is not usable:
        // leave the pending-confirmation overlay and let /login mount with
        // the explicit error (transient errors keep the retry card).
        if (
          (isUnauthorizedError(e) || isForbiddenError(e)) &&
          this.isOpCurrent(opId, token)
        ) {
          this.clearAuth()
          this.bootstrapError = isForbiddenError(e)
            ? e?.message || '当前账号无权访问'
            : e?.message || '登录凭据已失效，请重新登录'
        }
        throw e
      }
    },
    async login(username: string, password: string) {
      const tokenAtStart = getToken()
      const opId = ++authOpSeq
      bootstrapPromise = null
      const res = await apiFetchSessionAuth<{ AccessToken: string; User: EmbyUser }>('/emby/Users/AuthenticateByName', {
        method: 'POST',
        body: JSON.stringify({ Username: username, Pw: password }),
      })
      if (this.isIdentityNoLongerCurrent(opId, tokenAtStart)) {
        throw new Error('登录请求已被新的身份操作取代')
      }
      setToken(res.AccessToken)
      this.token = res.AccessToken
      this.user = res.User
      this.initialized = true
      this.bootstrapped = true
      this.bootstrapError = ''
      this.identityGen += 1
      syncApiSessionIdentity(res.User?.Id, { token: res.AccessToken, force: true })
      useAdminPluginsStore().reset()
      useAdminUiStore().reset()
      useLibraryViewsStore().reset()
    },
    async logout() {
      const boundToken = this.token || getToken()
      ++authOpSeq
      bootstrapPromise = null
      // Only wipe the shared storage slot if it still holds the credential
      // this session is bound to -- another tab may have already written a
      // newer login there, which must never be deleted by this tab's logout.
      const stillBound = Boolean(boundToken) && getToken() === boundToken
      this.revokeLocalIdentity(true, stillBound)
      if (boundToken) {
        // Fire-and-forget: the user must leave private routes immediately;
        // ending the old session on the server can finish asynchronously.
        void apiFetchWithTokenSnapshot('/emby/Sessions/Logout', boundToken, { method: 'POST' }).catch(() => {
          // ignore network errors on logout
        })
      }
    },
    /** Synchronously tears down the protected UI/caches before doing anything
     *  async. clearStorage=false mirrors local state without touching shared
     *  storage, used when another tab already wrote a newer credential there. */
    revokeLocalIdentity(keepInitialized: boolean, clearStorage = true) {
      if (clearStorage) setToken('')
      this.token = ''
      this.user = null
      this.bootstrapError = ''
      this.bootstrapLoading = false
      if (keepInitialized) this.bootstrapped = true
      this.identityGen += 1
      syncApiSessionIdentity('', { token: '', force: true })
      resetApiSessionState()
      useAdminPluginsStore().reset()
      useAdminUiStore().reset()
      useLibraryViewsStore().reset()
    },
    clearAuth() {
      ++authOpSeq
      bootstrapPromise = null
      this.revokeLocalIdentity(true)
    },
    /** Handles a token change written by another tab without writing shared storage again. */
    async handleExternalToken(nextToken: string): Promise<void> {
      const next = String(nextToken || '')
      if (!next) {
        this.handleExternalLogout()
        return
      }
      ++authOpSeq
      bootstrapPromise = null
      // Storage already holds nextToken; only mirror it locally.
      this.token = next
      this.user = null
      this.bootstrapError = ''
      this.bootstrapped = false
      this.bootstrapLoading = true
      this.identityGen += 1
      syncApiSessionIdentity('', { token: next, force: true })
      useAdminPluginsStore().reset()
      useAdminUiStore().reset()
      useLibraryViewsStore().reset()
      await this.bootstrap(true)
    },
    handleExternalLogout() {
      this.clearAuth()
    },
  },
})
