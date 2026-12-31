<template>
  <n-config-provider
    :theme="themeStore.naiveTheme"
    :theme-overrides="themeStore.naiveThemeOverrides"
    :locale="zhCN"
    :date-locale="dateZhCN"
    class="app-root"
  >
    <n-loading-bar-provider>
      <n-dialog-provider>
        <n-notification-provider>
          <n-message-provider>
            <div v-if="auth.bootstrapLoading && !auth.bootstrapped" class="app-boot-failure" role="status">
              <n-spin size="small" />
            </div>
            <div v-else-if="bootFailureVisible" class="app-boot-failure">
              <div class="app-boot-card" role="alert">
                <h1 class="app-boot-title">初始化失败</h1>
                <p class="app-boot-desc">{{ auth.bootstrapError || '无法连接服务器，请检查网络后重试。' }}</p>
                <div class="app-boot-actions">
                  <n-button type="primary" :loading="retrying" @click="retryBootstrap">重试</n-button>
                </div>
              </div>
            </div>
            <div v-else-if="identityConfirmPending" class="app-boot-failure">
              <div class="app-boot-card" role="alert">
                <h1 class="app-boot-title">需要确认登录身份</h1>
                <p class="app-boot-desc">账号凭据已保存，但确认登录身份时暂时失败。点击下方按钮重试，无需重新登录或创建账号。</p>
                <div class="app-boot-actions">
                  <n-button type="primary" :loading="retrying" @click="retryIdentityConfirm">重试身份确认</n-button>
                </div>
              </div>
            </div>
            <div v-else-if="!routerViewAuthorized" class="app-boot-failure" role="status">
              <n-spin size="small" />
            </div>
            <router-view v-else :key="auth.identityGen" />
          </n-message-provider>
        </n-notification-provider>
      </n-dialog-provider>
    </n-loading-bar-provider>
  </n-config-provider>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import {
  NButton,
  NConfigProvider,
  NDialogProvider,
  NLoadingBarProvider,
  NMessageProvider,
  NNotificationProvider,
  NSpin,
  dateZhCN,
  zhCN,
} from 'naive-ui'
import {
  TOKEN_STORAGE_KEY,
  getToken,
  onSessionRejected,
  type SessionRejectionDetail,
} from './api/client'
import { useAuthStore } from './stores/auth'
import { resolveAuthorizedTarget } from './router/guard'
import { useLibraryViewsStore } from './stores/libraryViews'
import { useThemeStore } from './stores/theme'

const themeStore = useThemeStore()
const auth = useAuthStore()
const viewsStore = useLibraryViewsStore()
const router = useRouter()

const retrying = ref(false)
let unsubscribeRejection: (() => void) | null = null

const bootFailureVisible = computed(
  () =>
    Boolean(auth.bootstrapError) &&
    !auth.bootstrapLoading &&
    (!auth.bootstrapped || router.currentRoute.value.name !== 'login')
)

// True while setup/login has stored a verified-pending token (initialized,
// token present) but Me has not yet confirmed an actual user -- e.g. Me
// failed transiently right after setup. Must be checked independently of
// bootFailureVisible/routerViewAuthorized: the router guard redirects an
// initialized-but-unconfirmed /setup route away to /login before
// SetupView's own retry button could ever render, so the only reachable
// place left to offer that retry is here, at the App level.
const identityConfirmPending = computed(
  () => auth.initialized && Boolean(auth.token) && !auth.user && !auth.bootstrapLoading,
)

async function retryIdentityConfirm() {
  if (retrying.value) return
  retrying.value = true
  try {
    await auth.retryIdentityConfirmation()
    await reevaluateCurrentRoute()
    const route = router.currentRoute.value
    if (auth.isAuthenticated && (route.name === 'login' || route.name === 'setup')) {
      const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : '/'
      await router.replace(redirect)
    }
  } catch {
    // A definitive auth failure may have revoked the pending identity and
    // set bootstrapError; route the user to /login where the error is shown.
    await reevaluateCurrentRoute()
  } finally {
    retrying.value = false
  }
}

// The protected router-view must never mount under an identity it has not
// yet verified is authorized for the current route: bootstrap must be
// finished without error, AND the currently resolved route must itself
// check out against resolveAuthorizedTarget. A route that resolves to a
// redirect target (not literal true) stays unmounted behind this overlay
// until reevaluateCurrentRoute's navigation actually lands -- including the
// instant right after bootstrap/identity changes but before that async
// navigation settles, which is exactly the window a demoted or swapped
// user could otherwise have a protected page mounted under their new,
// unauthorized identity.
const routerViewAuthorized = computed(() => {
  if (!auth.bootstrapped || auth.bootstrapLoading) return false
  const current = router.currentRoute.value
  if (!current) return false
  if (resolveAuthorizedTarget(current, auth) !== true) return false
  // Public routes (notably /login) must stay mountable so a bootstrap auth
  // error can be shown on the login page instead of a dead spinner/card.
  if (auth.bootstrapError && !current.meta?.public) return false
  return true
})

async function reevaluateCurrentRoute() {
  const current = router.currentRoute.value
  if (!current) return
  const target = resolveAuthorizedTarget(current, auth)
  if (target !== true) {
    // Authorization no longer allows the currently mounted route (e.g. an
    // admin was just demoted, or the session was revoked): force
    // navigation away explicitly instead of relying on a same-path
    // replace(), which does not reliably re-trigger navigation guards.
    try {
      await router.replace(target)
    } catch {
      // ignore
    }
    return
  }
  try {
    await router.replace(current.fullPath)
  } catch {
    // navigation guards may cancel a redirect to the same route; login guard handles auth loss
  }
}

async function retryBootstrap() {
  if (retrying.value) return
  retrying.value = true
  try {
    await auth.bootstrap(true)
    // Run the unified authorization routing for ANY result that actually
    // determined an init state -- not authenticated. An unauthenticated,
    // uninitialized (needs setup), or freshly-revoked outcome all need
    // reevaluateCurrentRoute to route away from whatever protected route
    // the user was stuck on before this retry (e.g. an offline direct
    // link to /admin). Only an still-undetermined bootstrap (bootstrapError
    // still set) skips routing and keeps showing the retryable failure card.
    if (auth.bootstrapped) {
      await reevaluateCurrentRoute()
      const route = router.currentRoute.value
      if (auth.isAuthenticated && (route.name === 'login' || route.name === 'setup')) {
        const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : '/'
        await router.push(redirect)
      }
    }
  } finally {
    retrying.value = false
  }
}

function onStorage(e: StorageEvent) {
  if (e.key !== null && e.key !== TOKEN_STORAGE_KEY) return
  // Storage events can arrive out of order relative to another tab's own
  // writes (e.g. a stale delete queued before a newer login already landed
  // there). Always act on the CURRENT value in storage, never the event's
  // reported value, so a late delete can never clobber a newer login.
  const current = getToken()
  if (!current) {
    auth.handleExternalLogout()
    void redirectToLoginIfNeeded()
    return
  }
  if (current === auth.token) return
  void auth.handleExternalToken(current).then(() => reevaluateCurrentRoute())
}

async function redirectToLoginIfNeeded() {
  const current = router.currentRoute.value
  if (!current || current.meta?.public) return
  await router.replace({ name: 'login', query: { redirect: current.fullPath } })
}

function handleSessionRejection(detail: SessionRejectionDetail) {
  if (!detail?.identity) return
  if (detail.kind === 'unauthorized') {
    // Runtime 401: immediately tear down private content and re-authenticate.
    auth.clearAuth()
    void redirectToLoginIfNeeded()
    return
  }
  if (detail.kind === 'identity_drift') {
    // Storage drifted to a new token without this tab's own storage event
    // ever firing (same-tab writes don't raise one). Reuse the identical
    // cross-tab-token-change recovery path: revoke the stale Pinia
    // identity and re-confirm whatever token is live in storage now via
    // Me, without discarding that new token the way clearAuth()/logout
    // would -- the drift may be a legitimate newer login, not an attack.
    void auth.handleExternalToken(getToken()).then(() => reevaluateCurrentRoute())
    return
  }
  // Resource-level 403 is handled by the owning view (clear affected data and
  // show an authorization message) without signing the user out.
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent('emby-lite:resource-forbidden', { detail }))
  }
}

watch(
  () => auth.user?.Id,
  () => {
    viewsStore.ensureSession()
  },
)

onMounted(() => {
  window.addEventListener('storage', onStorage)
  unsubscribeRejection = onSessionRejected(handleSessionRejection)
})
onBeforeUnmount(() => {
  window.removeEventListener('storage', onStorage)
  unsubscribeRejection?.()
  unsubscribeRejection = null
})
</script>

<style>
.app-root {
  min-height: 100vh;
}

.app-boot-failure {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 1.5rem;
}

.app-boot-card {
  width: 100%;
  max-width: 24rem;
  border: 1px solid var(--border);
  background: var(--surface);
  border-radius: 0.75rem;
  padding: 1.5rem;
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}

.app-boot-title {
  font-size: 1.125rem;
  font-weight: 700;
  color: var(--text-primary);
}

.app-boot-desc {
  font-size: 0.8rem;
  line-height: 1.6;
  color: var(--text-secondary);
  word-break: break-word;
}

.app-boot-actions {
  display: flex;
  justify-content: flex-end;
}
</style>
