import { defineStore } from 'pinia'
import {
  getApiSessionEpoch,
  getApiSessionUserId,
  isIdentityCurrent,
  type ApiIdentity,
} from '../api/client'

const VALID_PROJECTION_TYPES = new Set(['CollectionFolder', 'Folder', 'UserView', 'VirtualLibrary', 'BoxSet'])

function isExplicitProjectionEntity(lib: any, expectedId: string): boolean {
  if (!lib || typeof lib !== 'object') return false
  if (!lib.Id || String(lib.Id) !== expectedId) return false
  if (!lib.Name || typeof lib.Name !== 'string') return false
  const type = typeof lib.Type === 'string' ? lib.Type : ''
  const collectionType = typeof lib.CollectionType === 'string' ? lib.CollectionType : ''
  // Type is mandatory and must be one of the known library-container
  // shapes -- a missing or unrecognized Type never qualifies for the fast
  // projection, regardless of what CollectionType says.
  if (!type || !VALID_PROJECTION_TYPES.has(type)) return false
  if (String(lib.Id).startsWith('vlib-')) {
    return type === 'CollectionFolder' || type === 'Folder'
  }
  if (collectionType) {
    const validCollectionType =
      collectionType === 'movies' || collectionType === 'tvshows' || collectionType === 'boxsets' || collectionType === 'mixed'
    if (!validCollectionType) return false
    // CollectionType is only meaningful on an actual library container.
    // Type='Movie' (or any other non-container Type) paired with
    // CollectionType='movies' describes an ITEM mistaken for a library,
    // not a library with that collection type -- it must never qualify.
    return type === 'CollectionFolder' || type === 'UserView' || type === 'VirtualLibrary'
  }
  return type === 'Folder' || type === 'BoxSet'
}

/**
 * Session-scoped library projection store shared by AppLayout (sidebar) and
 * HomeView (home cards). Home and sidebar apply different section exclusions,
 * so their ordered projections stay separate, while normalized library metadata
 * is shared by Id and can never leak across users/sessions.
 *
 * Metadata is rebuilt from the latest home + sidebar slots so libraries removed
 * from a slot disappear instead of lingering in a monotonic map.
 */
export const useLibraryViewsStore = defineStore('libraryViews', {
  state: () => ({
    epoch: -1,
    userId: '',
    homeItems: [] as any[],
    homeLoaded: false,
    homeSlotSeq: 0,
    sidebarItems: [] as any[],
    sidebarLoaded: false,
    sidebarSlotSeq: 0,
    globalSeq: 0,
    invalidatedBeforeSeq: 0,
    metadata: {} as Record<string, any>,
  }),
  actions: {
    ensureSession() {
      const epoch = getApiSessionEpoch()
      const userId = getApiSessionUserId()
      if (epoch !== this.epoch || userId !== this.userId) {
        this.epoch = epoch
        this.userId = userId
        this.homeItems = []
        this.homeLoaded = false
        this.homeSlotSeq = 0
        this.sidebarItems = []
        this.sidebarLoaded = false
        this.sidebarSlotSeq = 0
        this.globalSeq = 0
        this.invalidatedBeforeSeq = 0
        this.metadata = {}
      }
    },
    rebuildMetadata() {
      const meta: Record<string, any> = {}
      const metaSeq: Record<string, number> = {}
      const take = (list: any[], seq: number) => {
        // A slot whose data was written before the last invalidation
        // watermark must never participate in the fast-projection rebuild,
        // even though its items can still be shown in the display list.
        // invalidateMetadata() only advances the watermark -- it does not
        // (and cannot) reach into and clear the slots themselves -- so
        // without this check the very next rebuild (triggered by either
        // slot's own next apply) would bring the pre-invalidation entries
        // straight back into metadata.
        if (seq <= this.invalidatedBeforeSeq) return
        for (const lib of list) {
          if (!lib || !lib.Id) continue
          if (!isExplicitProjectionEntity(lib, String(lib.Id))) continue
          const id = String(lib.Id)
          // Merge by slot freshness using a single GLOBAL monotonic
          // sequence (assigned at apply time), not independent per-slot
          // counters: two independent counters are never comparable
          // against each other, so a tie (or just the wrong counter being
          // larger) could let a slow-to-arrive stale home refresh clobber
          // an already-newer sidebar projection, or vice versa.
          if (meta[id] !== undefined && (metaSeq[id] ?? -1) > seq) continue
          meta[id] = lib
          metaSeq[id] = seq
        }
      }
      take(this.sidebarItems, this.sidebarSlotSeq)
      take(this.homeItems, this.homeSlotSeq)
      this.metadata = meta
    },
    // Advances the global invalidation watermark and immediately rebuilds
    // metadata so resolveProjection() callers (LibraryView) miss and fetch
    // fresh details instead of reusing a now-possibly-stale entry. Unlike a
    // plain "this.metadata = {}" clear, this watermark also prevents EITHER
    // slot's already-loaded (pre-invalidation) items from being merged back
    // into metadata on their own next incidental rebuild -- only a slot
    // that is explicitly re-applied AFTER this call (getting a fresh,
    // higher sequence number) can repopulate an entry.
    invalidateMetadata() {
      this.invalidatedBeforeSeq = ++this.globalSeq
      this.rebuildMetadata()
    },
    matchesIdentity(identity?: ApiIdentity | null): boolean {
      this.ensureSession()
      if (!identity) return true
      if (!isIdentityCurrent(identity)) return false
      return identity.epoch === this.epoch && identity.userId === this.userId
    },
    applyHomeViews(items: any[], identity?: ApiIdentity | null) {
      if (identity && !this.matchesIdentity(identity)) return false
      this.ensureSession()
      // Display slot: keep the full backend-authorized, ordered list as-is
      // (including a CollectionFolder with no CollectionType) -- only the
      // fast-projection cache built by rebuildMetadata() below applies the
      // strict filter, so an entry missing metadata still navigates to its
      // detail page instead of disappearing from the slot entirely.
      this.homeItems = Array.isArray(items) ? items : []
      this.homeSlotSeq = ++this.globalSeq
      this.homeLoaded = true
      this.rebuildMetadata()
      return true
    },
    applySidebarViews(items: any[], identity?: ApiIdentity | null) {
      if (identity && !this.matchesIdentity(identity)) return false
      this.ensureSession()
      this.sidebarItems = Array.isArray(items) ? items : []
      this.sidebarSlotSeq = ++this.globalSeq
      this.sidebarLoaded = true
      this.rebuildMetadata()
      return true
    },
    getMetadata(libId: string): any | undefined {
      this.ensureSession()
      if (!libId) return undefined
      const meta = this.metadata[libId]
      if (!meta) return undefined
      if (!isExplicitProjectionEntity(meta, libId)) return undefined
      return meta
    },
    getHomeViews(): any[] {
      this.ensureSession()
      return this.homeItems
    },
    getSidebarViews(): any[] {
      this.ensureSession()
      return this.sidebarItems
    },
    reset() {
      this.epoch = -1
      this.userId = ''
      this.homeItems = []
      this.homeLoaded = false
      this.homeSlotSeq = 0
      this.sidebarItems = []
      this.sidebarLoaded = false
      this.sidebarSlotSeq = 0
      this.globalSeq = 0
      this.invalidatedBeforeSeq = 0
      this.metadata = {}
    },
  },
})
