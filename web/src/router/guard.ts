import type { RouteLocationNormalized, RouteLocationRaw } from 'vue-router'
import type { useAuthStore } from '../stores/auth'

type AuthStore = ReturnType<typeof useAuthStore>

/**
 * Shared authorization check for a target route, extracted so it can run
 * both as the global navigation guard AND to re-authorize the currently
 * mounted route after an identity change (storage sync, bootstrap retry)
 * without depending on a same-path router.replace() to re-trigger guards.
 *
 * Callers must already have ensured auth.bootstrapped is true (or handle
 * the boot-failure screen themselves) before calling this.
 */
export function resolveAuthorizedTarget(
  to: RouteLocationNormalized,
  auth: AuthStore,
): RouteLocationRaw | true {
  if (!auth.initialized) {
    return to.name !== 'setup' ? { name: 'setup' } : true
  }
  if (to.name === 'setup') {
    return auth.isAuthenticated ? { name: 'home' } : { name: 'login' }
  }
  if (!to.meta.public && !auth.isAuthenticated) {
    return { name: 'login', query: { redirect: to.fullPath } }
  }
  if (to.meta.admin && !auth.isAdmin) return { name: 'home' }
  return true
}
