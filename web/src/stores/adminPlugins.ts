import { defineStore } from 'pinia'
import { computed, reactive, ref } from 'vue'
import { getPlugin, getPlugins, setPluginEnabled, unwrapPluginToggle, type PluginInfo } from '../api/client'

export interface RefreshOptions {
  force?: boolean
}

export interface PluginDetailFetchResult {
  stale: boolean
  plugin: PluginInfo | null
}

export interface TogglePluginOutcome {
  stale: boolean
  plugin: PluginInfo | null
  enabled: boolean
  name: string
  warning?: string
  cache_invalidation_pending?: boolean
}

/**
 * Shared admin plugin registry bridging AdminView, PluginManagementTab,
 * PluginDetailTab and the sidebar 2nd-level plugin entries.
 *
 * Concurrency model:
 * - itemVersions holds a monotonic version stamp per plugin id. Every
 *   authoritative write (toggle start/commit, detail fetch apply, list merge)
 *   bumps the stamp so any earlier-started GET is rejected when it lands.
 * - togglingIds tracks per-id in-flight writes; toggle promises are shared by
 *   id and the state is released inside the store regardless of which page
 *   initiated them (component-local tokens only gate UI feedback).
 * - refresh() dedupes an in-flight list request and merges by id: items whose
 *   version changed while the request was in flight keep their newer local
 *   value, while other items are filled in from the server snapshot.
 * - sessionGen is bumped by reset() (logout/account switch) so callbacks from
 *   the previous session are discarded instead of mutating the new session.
 */
export const useAdminPluginsStore = defineStore('adminPlugins', () => {
  const plugins = ref<PluginInfo[]>([])
  const loaded = ref(false)
  const loading = ref(false)
  const togglingIds = reactive<Record<string, boolean>>({})

  const itemVersions = new Map<string, number>()
  let versionClock = 0
  let sessionGen = 0

  let inFlightRefresh: Promise<void> | null = null
  let inFlightRefreshGen = 0
  const togglePromises = new Map<string, Promise<TogglePluginOutcome>>()

  const enabledPlugins = computed(() =>
    plugins.value
      .filter((p) => p.enabled)
      .slice()
      .sort((a, b) => (a.order ?? Number.MAX_SAFE_INTEGER) - (b.order ?? Number.MAX_SAFE_INTEGER)),
  )

  function bumpItemVersion(id: string): number {
    const next = ++versionClock
    itemVersions.set(id, next)
    return next
  }

  function getItemVersion(id: string): number {
    return itemVersions.get(id) ?? 0
  }

  function findPlugin(id: string): PluginInfo | undefined {
    return plugins.value.find((p) => p.id === id)
  }

  function isToggling(id: string): boolean {
    return Boolean(togglingIds[id])
  }

  function mergePluginLocal(info: PluginInfo) {
    const idx = plugins.value.findIndex((p) => p.id === info.id)
    if (idx >= 0) {
      const next = plugins.value.slice()
      next[idx] = info
      plugins.value = next
    } else {
      plugins.value = [...plugins.value, info]
    }
  }

  /** Version-checked upsert of a single plugin snapshot; returns false when stale. */
  function upsertPlugin(info: PluginInfo, expectedVersion?: number): boolean {
    if (expectedVersion !== undefined && getItemVersion(info.id) !== expectedVersion) {
      return false
    }
    bumpItemVersion(info.id)
    mergePluginLocal(info)
    return true
  }

  function applyToggleResult(id: string, enabled: boolean, updated?: PluginInfo | null) {
    const stamp = bumpItemVersion(id)
    if (updated) {
      if (updated.id !== id) itemVersions.set(updated.id, stamp)
      mergePluginLocal(updated)
      return
    }
    const idx = plugins.value.findIndex((p) => p.id === id)
    if (idx >= 0) {
      const next = plugins.value.slice()
      next[idx] = { ...next[idx], enabled }
      plugins.value = next
    }
  }

  /**
   * Merges a full server snapshot by id. Any item whose version moved while
   * the request was in flight (in-flight toggle or newer detail fetch) wins
   * over the older snapshot; everything else is refreshed from the server and
   * the full list is completed for the first load.
   */
  function mergeServerList(list: PluginInfo[], baseVersions: Map<string, number>) {
    const server = Array.isArray(list) ? list : []
    const merged: PluginInfo[] = []
    const seen = new Set<string>()
    for (const item of server) {
      if (!item?.id) continue
      seen.add(item.id)
      const base = baseVersions.get(item.id) ?? 0
      const current = getItemVersion(item.id)
      const local = findPlugin(item.id)
      if (current !== base && local) {
        merged.push(local)
      } else {
        bumpItemVersion(item.id)
        merged.push(item)
      }
    }
    for (const local of plugins.value) {
      if (seen.has(local.id)) continue
      const base = baseVersions.get(local.id) ?? 0
      if (getItemVersion(local.id) !== base) {
        merged.push(local)
      }
    }
    plugins.value = merged
  }

  /** Fetches the full plugin list; reuses an in-flight request and honours loaded state. */
  function refresh(options: RefreshOptions = {}): Promise<void> {
    const force = Boolean(options.force)
    if (inFlightRefresh && inFlightRefreshGen === sessionGen) {
      return inFlightRefresh
    }
    if (!force && loaded.value) {
      return Promise.resolve()
    }
    const gen = sessionGen
    const baseVersions = new Map(itemVersions)
    loading.value = true
    const task = (async () => {
      try {
        const res = await getPlugins()
        if (gen !== sessionGen) return
        mergeServerList(res?.plugins, baseVersions)
        loaded.value = true
      } finally {
        if (gen === sessionGen && inFlightRefreshGen === gen) {
          inFlightRefresh = null
          inFlightRefreshGen = 0
          loading.value = false
        }
      }
    })()
    inFlightRefresh = task
    inFlightRefreshGen = gen
    return task
  }

  /**
   * Fetches a single plugin detail with version validation. If a newer write
   * or list merge landed while the GET was in flight the stale response is
   * discarded and the live store value is returned instead.
   */
  async function fetchPluginDetail(id: string): Promise<PluginDetailFetchResult> {
    const gen = sessionGen
    const startVersion = getItemVersion(id)
    let info: PluginInfo
    try {
      info = await getPlugin(id)
    } catch (e) {
      if (gen !== sessionGen) {
        return { stale: true, plugin: null }
      }
      throw e
    }
    if (gen !== sessionGen) {
      return { stale: true, plugin: null }
    }
    if (getItemVersion(id) !== startVersion) {
      return { stale: true, plugin: findPlugin(id) ?? null }
    }
    const applied = upsertPlugin(info, startVersion)
    return { stale: !applied, plugin: applied ? info : findPlugin(id) ?? null }
  }

  /**
   * Executes a plugin enable/disable PUT independently of the current route.
   * The store is updated on success even if the initiating page was left
   * behind; togglingIds is always released in the store's own finally block.
   */
  function togglePlugin(id: string, enabled: boolean): Promise<TogglePluginOutcome> {
    const existing = togglePromises.get(id)
    if (existing && togglingIds[id]) {
      return existing
    }
    const gen = sessionGen
    const currentName = findPlugin(id)?.name || id
    togglingIds[id] = true
    // Invalidate any list refresh or detail GET started before this write.
    bumpItemVersion(id)
    const task = (async (): Promise<TogglePluginOutcome> => {
      try {
        const res = await setPluginEnabled(id, enabled)
        if (gen !== sessionGen) {
          return { stale: true, plugin: null, enabled, name: currentName }
        }
        const { plugin: updated, warning, cache_invalidation_pending } = unwrapPluginToggle(res)
        const name = updated?.name || findPlugin(id)?.name || currentName
        applyToggleResult(id, enabled, updated)
        return {
          stale: false,
          plugin: updated ?? findPlugin(id) ?? null,
          enabled,
          name,
          warning,
          cache_invalidation_pending,
        }
      } catch (e) {
        if (gen !== sessionGen) {
          return { stale: true, plugin: null, enabled, name: currentName }
        }
        throw e
      } finally {
        if (gen === sessionGen) {
          delete togglingIds[id]
          togglePromises.delete(id)
        }
      }
    })()
    togglePromises.set(id, task)
    return task
  }

  function reset() {
    sessionGen += 1
    itemVersions.clear()
    versionClock = 0
    for (const key of Object.keys(togglingIds)) {
      delete togglingIds[key]
    }
    togglePromises.clear()
    inFlightRefresh = null
    inFlightRefreshGen = 0
    plugins.value = []
    loaded.value = false
    loading.value = false
  }

  return {
    plugins,
    loaded,
    loading,
    togglingIds,
    enabledPlugins,
    findPlugin,
    isToggling,
    upsertPlugin,
    fetchPluginDetail,
    togglePlugin,
    refresh,
    reset,
  }
})
