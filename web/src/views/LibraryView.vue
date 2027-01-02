<template>
  <div class="space-y-5">
    <!-- Frosted Glass Header & Multi-Facet Filter Bar -->
    <div class="glass-panel rounded-3xl p-4 sm:p-5 space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex items-center gap-3 min-w-0">
          <button
            v-if="parentType === 'Folder' && (parentBackId || parentLibraryId)"
            type="button"
            class="shrink-0 w-7 h-7 rounded-lg glass-pill text-ink-secondary hover:text-[var(--accent)] transition flex items-center justify-center"
            title="返回上一层"
            aria-label="返回上一层目录"
            @click="goParent"
          >
            <svg class="w-4 h-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
              <path d="M15 18l-6-6 6-6" />
            </svg>
          </button>
          <h1 class="text-xl sm:text-2xl font-bold text-ink tracking-tight truncate">{{ title }}</h1>
          <span class="px-2.5 py-0.5 rounded-full text-xs font-semibold neu-inset text-ink-secondary shrink-0">
            {{ total }} 项
          </span>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <n-input
            v-model:value="search"
            size="small"
            placeholder="关键词 / 拼音首字母..."
            clearable
            class="w-44 sm:w-56"
            @keyup.enter="reload"
          />
          <n-select
            v-model:value="sortBy"
            size="small"
            :options="sortOptions"
            class="w-32"
            @update:value="reload"
          />
          <button
            type="button"
            class="h-7 px-2.5 rounded-lg glass-pill text-xs font-medium text-ink-secondary hover:text-[var(--accent)] transition"
            :title="sortOrder === 'Descending' ? '当前降序，点击切换升序' : '当前升序，点击切换降序'"
            @click="toggleSortOrder"
          >
            <IconArrowDown v-if="sortOrder === 'Descending'" class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
            <IconArrowUp v-else class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
            {{ sortOrder === 'Descending' ? '降序' : '升序' }}
          </button>
          <button
            type="button"
            class="h-7 px-2.5 rounded-lg glass-pill text-xs font-medium text-ink-secondary hover:text-[var(--accent)] transition"
            @click="compactGrid = !compactGrid"
          >
            <IconLayoutGrid v-if="compactGrid" class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
            <IconGrid2x2X v-else class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
            {{ compactGrid ? '舒适网格' : '紧凑网格' }}
          </button>
        </div>
      </div>

      <!-- Facets Row: Type / Genre / Year / Quick Filters -->
      <div class="flex flex-wrap items-center gap-2">
        <div class="flex items-center gap-1 p-1 rounded-xl neu-inset">
          <button
            v-for="opt in typeFilterOptions"
            :key="opt.value"
            type="button"
            :aria-pressed="typeFilter === opt.value"
            class="px-2.5 py-1 rounded-lg text-xs font-medium transition"
            :class="
              typeFilter === opt.value
                ? 'bg-[var(--surface)] text-[var(--accent)] shadow-sm'
                : 'text-ink-muted hover:text-ink'
            "
            @click="selectType(opt.value)"
          >
            {{ opt.label }}
          </button>
        </div>

        <n-select
          v-if="genreOptions.length > 0"
          v-model:value="selectedGenre"
          size="small"
          clearable
          filterable
          placeholder="全部类型"
          :options="genreOptions"
          class="w-32"
          @update:value="reload"
        />

        <n-select
          v-if="yearOptions.length > 0"
          v-model:value="selectedYear"
          size="small"
          clearable
          filterable
          placeholder="全部年份"
          :options="yearOptions"
          class="w-28"
          @update:value="reload"
        />

        <button
          type="button"
          class="filter-chip"
          :class="{ 'filter-chip-active': favOnly }"
          :aria-pressed="favOnly"
          @click="toggleFav"
        >
          <IconHeart class="w-3.5 h-3.5 inline -mt-0.5" :fill="favOnly ? 'currentColor' : 'none'" aria-hidden="true" />
          仅看收藏
        </button>

        <button
          type="button"
          class="filter-chip"
          :class="{ 'filter-chip-active': unplayedOnly }"
          :aria-pressed="unplayedOnly"
          @click="toggleUnplayed"
        >
          <IconCircleDot v-if="unplayedOnly" class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          <IconCircle v-else class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          仅看未看
        </button>

        <button
          v-if="filtersError"
          type="button"
          class="px-2.5 py-1 rounded-xl text-xs font-medium text-[var(--text-secondary)] hover:bg-surface-hover transition"
          role="status"
          @click="retryFilters"
        >
          {{ filtersError }} · 点击重试
        </button>
        <button
          v-if="hasActiveFilters"
          type="button"
          class="px-2.5 py-1 rounded-xl text-xs font-medium text-[var(--text-secondary)] hover:bg-surface-hover transition"
          @click="resetFilters"
        >
          重置筛选
        </button>
      </div>

      <!-- A-Z Alphabet Quick Jump Strip -->
      <div class="flex items-center gap-1 overflow-x-auto pb-0.5 scrollbar-none">
        <button
          type="button"
          class="alpha-pill"
          :class="{ 'alpha-pill-active': !letter }"
          @click="selectLetter('')"
        >
          全部
        </button>
        <button
          v-for="ch in alphabet"
          :key="ch"
          type="button"
          class="alpha-pill"
          :class="{ 'alpha-pill-active': letter === ch }"
          @click="selectLetter(ch)"
        >
          {{ ch }}
        </button>
      </div>
    </div>

    <!-- Content Area -->
    <PosterSkeleton v-if="loading && items.length === 0" :count="18" :compact="compactGrid" />

    <StateBlock
      v-else-if="metaError"
      kind="error"
      title="目录信息加载失败"
      :description="metaError"
    >
      <n-button type="primary" @click="retryMeta">重试加载目录</n-button>
    </StateBlock>

    <StateBlock
      v-else-if="loadError"
      kind="error"
      title="媒体库加载失败"
      :description="loadError"
    >
      <n-button type="primary" @click="reload(true)">重试</n-button>
    </StateBlock>

    <div
      v-if="refreshError && !loading && !metaError && !loadError"
      class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--surface)] px-4 py-2 text-xs text-ink-secondary"
      role="status"
    >
      <span>{{ refreshError }}</span>
      <n-button size="tiny" secondary @click="reload(true)">重试刷新</n-button>
    </div>

    <StateBlock
      v-if="items.length === 0 && !loading && !metaError && !loadError"
      kind="no-result"
      title="没有匹配的影视内容"
      :description="hasActiveFilters ? '当前筛选条件下没有结果，试试放宽条件。' : '这个媒体库还没有扫描到内容。'"
    >
      <n-button v-if="hasActiveFilters" secondary @click="resetFilters">清除当前筛选条件</n-button>
    </StateBlock>

    <template v-else-if="!loading && !metaError && !loadError">
      <div class="poster-grid" :class="{ 'poster-grid-compact': compactGrid }">
        <PosterCard v-for="item in items" :key="item.Id" :item="item" :compact="compactGrid" />
      </div>

      <!-- Infinite Scroll Sentinel & Status -->
      <div ref="sentinelRef" class="py-6 flex flex-col items-center justify-center gap-2">
        <div v-if="loadingMore" class="flex items-center gap-2 text-xs text-ink-muted glass-pill px-4 py-2 rounded-lg" role="status">
          <span class="w-1.5 h-1.5 rounded-full animate-pulse" style="background: var(--accent)" aria-hidden="true"></span>
          <span>正在加载更多…</span>
        </div>
        <div v-else-if="loadMoreError" class="flex items-center gap-2 text-xs text-ink-secondary" role="status">
          <span>{{ loadMoreError }}</span>
          <n-button size="tiny" secondary @click="loadMore">重试加载更多</n-button>
        </div>
        <div v-else-if="hasMore" class="flex items-center gap-2">
          <n-button secondary @click="loadMore">加载更多（已显示 {{ items.length }} / {{ total }}）</n-button>
          <n-button v-if="filtersError" size="tiny" tertiary @click="retryFilters">{{ filtersError }} · 重试加载筛选</n-button>
        </div>
        <n-button v-else-if="filtersError" size="tiny" secondary @click="retryFilters">重试加载筛选</n-button>
        <div v-else class="text-xs text-ink-muted">
          已展示全部 {{ total }} 项内容
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NInput, NSelect } from 'naive-ui'
import IconArrowDown from '~icons/lucide/arrow-down'
import IconArrowUp from '~icons/lucide/arrow-up'
import IconCircle from '~icons/lucide/circle'
import IconCircleDot from '~icons/lucide/circle-dot'
import IconGrid2x2X from '~icons/lucide/grid-2x2-x'
import IconHeart from '~icons/lucide/heart'
import IconLayoutGrid from '~icons/lucide/layout-grid'
import {
  apiFetch,
  apiFetchCached,
  captureApiIdentity,
  getPathResourceRevision,
  evictApiCache,
  evictApiCacheExact,
  prefixOverlaps,
  isAbortError,
  isForbiddenError,
  isTimeoutError,
  onResourceInvalidated,
  type ApiIdentity,
} from '../api/client'
import { useAuthStore } from '../stores/auth'
import { useLibraryViewsStore } from '../stores/libraryViews'
import PosterCard from '../components/PosterCard.vue'
import PosterSkeleton from '../components/PosterSkeleton.vue'
import StateBlock from '../components/StateBlock.vue'

const PAGE_SIZE = 48
const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'.split('')

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const viewsStore = useLibraryViewsStore()

const title = ref('媒体库')
const items = ref<any[]>([])
const total = ref(0)
const hasMore = ref(false)
const loading = ref(false)
const loadingMore = ref(false)
const loadError = ref('')
const refreshError = ref('')
const metaError = ref('')
const filtersError = ref('')
const loadMoreError = ref('')

const search = ref(typeof route.query.q === 'string' ? route.query.q : '')
const sortBy = ref('DateCreated')
const sortOrder = ref<'Ascending' | 'Descending'>('Descending')
const favOnly = ref(route.query.fav === '1')
const unplayedOnly = ref(false)
const typeFilter = ref<string>('all')
const collectionType = ref('')
const parentType = ref('')
const parentBackId = ref('')
const parentLibraryId = ref('')
const selectedGenre = ref<string | null>(null)
const selectedYear = ref<number | null>(null)
const letter = ref('')
const compactGrid = ref(false)

const genreOptions = ref<{ label: string; value: string }[]>([])
const yearOptions = ref<{ label: string; value: number }[]>([])

const sentinelRef = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null
let searchTimer: number | undefined
let requestGen = 0
let metaGen = 0
let metaGenLibId: string | null = null
let disposed = false
let metaCtrl: AbortController | null = null
let filtersCtrl: AbortController | null = null
let itemsCtrl: AbortController | null = null
let appendCtrl: AbortController | null = null
let metaLoadedRouteKey = ''
let metaForceRefresh = false
let filtersRouteKey = ''
let filtersRevision = 0
let suppressSearchWatch = false
let unsubscribeInvalidation: (() => void) | null = null

interface CommittedQuery {
  uid: string
  params: URLSearchParams
  routeToken: string
}

let committed: CommittedQuery | null = null
let hasAppendedPages = false
let firstPageCount = 0

const sortOptions = [
  { label: '最近添加', value: 'DateCreated' },
  { label: '最近更新', value: 'DateLastContentAdded' },
  { label: '按名称', value: 'SortName' },
  { label: '发行日期', value: 'PremiereDate' },
  { label: '按年份', value: 'ProductionYear' },
  { label: '按评分', value: 'CommunityRating' },
  { label: '最近观看', value: 'DatePlayed' },
  { label: '随机发现', value: 'Random' },
]

const typeFilterOptions = computed<{ label: string; value: string }[]>(() => {
  const libId = String(route.params.id || '')
  if (collectionType.value === 'boxsets') {
    return [
      { label: '全部', value: 'all' },
      { label: '合集', value: 'BoxSet' },
    ]
  }
  const opts = [
    { label: '全部', value: 'all' },
    { label: '电影', value: 'Movie' },
    { label: '剧集', value: 'Series' },
  ]
  if (libId && libId !== 'all' && !libId.startsWith('vlib-') && parentType.value !== 'Folder') {
    opts.push({ label: '文件夹', value: 'Folder' })
  }
  return opts
})

const hasActiveFilters = computed(() =>
  Boolean(
    search.value.trim() ||
      favOnly.value ||
      unplayedOnly.value ||
      typeFilter.value !== 'all' ||
      selectedGenre.value ||
      selectedYear.value ||
      letter.value,
  ),
)

function abortController(ctrl: AbortController | null) {
  if (!ctrl) return
  try {
    ctrl.abort()
  } catch {
    // ignore abort errors
  }
}

function currentRouteToken(): string {
  const id = String(route.params.id || '')
  const q = typeof route.query.q === 'string' ? route.query.q : ''
  const fav = route.query.fav === '1' ? '1' : ''
  return `${id}|${q}|${fav}`
}

function isIdentityCurrent(identity: ApiIdentity | null | undefined): boolean {
  if (!identity) return false
  return identity.epoch === captureApiIdentity().epoch && identity.userId === captureApiIdentity().userId
}

function isAlive(gen: number): boolean {
  return !disposed && gen === requestGen
}

// metaGen is independent of requestGen: it must only move on an actual
// library switch or an explicit forced/invalidated refetch -- never on a
// favorite/sort/filter change, which bumps requestGen but leaves the
// directory's own metadata (and any in-flight background correction of it)
// just as valid as before. Using requestGen here would silently drop a
// still-current background meta correction the instant the user touched an
// unrelated filter control while it was in flight.
function isMetaAlive(mgen: number): boolean {
  return !disposed && mgen === metaGen
}


function buildQueryParams(startIndex: number): URLSearchParams {
  const libId = String(route.params.id || '')
  const isFolderBrowse = parentType.value === 'Folder' || typeFilter.value === 'Folder'
  const hasMediaSubFilter = Boolean(
    search.value.trim() ||
      letter.value ||
      selectedGenre.value ||
      selectedYear.value ||
      favOnly.value ||
      unplayedOnly.value ||
      (typeFilter.value !== 'all' && typeFilter.value !== 'Folder'),
  )
  const browseDirectoryDirectly = isFolderBrowse && !hasMediaSubFilter

  const prependIsFolder = browseDirectoryDirectly && sortBy.value !== 'Random'
  const effectiveSortBy = prependIsFolder ? `IsFolder,${sortBy.value}` : sortBy.value
  const effectiveSortOrder = prependIsFolder ? `Ascending,${sortOrder.value}` : sortOrder.value

  const params = new URLSearchParams({
    StartIndex: String(startIndex),
    Limit: String(PAGE_SIZE),
    SortBy: effectiveSortBy,
    SortOrder: effectiveSortOrder,
  })

  if (libId && libId !== 'all') {
    params.set('ParentId', libId)
  }

  if (browseDirectoryDirectly) {
    params.set('IncludeItemTypes', 'Movie,Series,Video,Folder')
  } else {
    params.set('Recursive', 'true')
    if (typeFilter.value !== 'all' && typeFilter.value !== 'Folder') {
      params.set('IncludeItemTypes', typeFilter.value)
    } else if (collectionType.value === 'boxsets') {
      params.set('IncludeItemTypes', 'BoxSet')
    } else if (collectionType.value === 'movies') {
      params.set('IncludeItemTypes', 'Movie')
    } else if (collectionType.value === 'tvshows') {
      params.set('IncludeItemTypes', 'Series')
    } else {
      params.set('IncludeItemTypes', 'Movie,Series')
    }
  }

  if (search.value.trim()) {
    params.set('SearchTerm', search.value.trim())
  }
  if (letter.value) {
    params.set('NameStartsWith', letter.value)
  }
  if (selectedGenre.value) {
    params.set('Genres', selectedGenre.value)
  }
  if (selectedYear.value) {
    params.set('Years', String(selectedYear.value))
  }
  if (favOnly.value) {
    params.set('IsFavorite', 'true')
  }
  if (unplayedOnly.value) {
    params.set('IsPlayed', 'false')
  }
  return params
}

function normalizeTypeFilterForMeta() {
  if (collectionType.value === 'boxsets') {
    if (typeFilter.value !== 'all' && typeFilter.value !== 'BoxSet') typeFilter.value = 'all'
  } else if (typeFilter.value === 'BoxSet') {
    typeFilter.value = 'all'
  } else if (parentType.value === 'Folder' && typeFilter.value === 'Folder') {
    typeFilter.value = 'all'
  }
}

function clearMetaState(libId: string) {
  collectionType.value = ''
  parentType.value = ''
  parentBackId.value = ''
  parentLibraryId.value = ''
  if (libId && libId !== 'all') {
    title.value = '媒体库'
  } else if (favOnly.value) {
    title.value = '我的收藏'
  } else if (search.value.trim()) {
    title.value = `搜索：${search.value.trim()}`
  } else {
    title.value = '全部影视'
  }
}

function applyLibraryProjection(lib: any, libId: string, identity: ApiIdentity) {
  if (!viewsStore.matchesIdentity(identity)) return
  title.value = String(lib?.Name || '媒体库')
  collectionType.value = String(lib?.CollectionType || '')
  parentType.value = String(lib?.Type || 'CollectionFolder')
  parentBackId.value = ''
  parentLibraryId.value = libId
  normalizeTypeFilterForMeta()
}

const VALID_LIBRARY_TYPES = new Set(['CollectionFolder', 'Folder', 'BoxSet', 'UserView', 'VirtualLibrary'])

function applyItemMeta(info: any, targetId: string, identity: ApiIdentity): boolean {
  if (!viewsStore.matchesIdentity(identity)) return false
  if (!info || typeof info !== 'object') return false
  if (!info.Id || String(info.Id) !== targetId) return false
  if (!info.Type || typeof info.Type !== 'string' || !VALID_LIBRARY_TYPES.has(info.Type)) return false
  title.value = info.Name || '媒体库'
  collectionType.value = String(info.CollectionType || '')
  parentType.value = String(info.Type || '')
  parentBackId.value = String(info.ParentId || '')
  parentLibraryId.value = String(info.LibraryId || '')
  normalizeTypeFilterForMeta()
  return true
}

function applyDefaultMeta(libId: string) {
  collectionType.value = ''
  parentType.value = ''
  parentBackId.value = ''
  parentLibraryId.value = ''
  if (libId && libId !== 'all') {
    title.value = '媒体库'
  } else if (favOnly.value) {
    title.value = '我的收藏'
  } else if (search.value.trim()) {
    title.value = `搜索：${search.value.trim()}`
  } else {
    title.value = '全部影视'
  }
  normalizeTypeFilterForMeta()
}

function resolveProjection(libId: string): any | undefined {
  if (!libId || libId === 'all') return undefined
  return viewsStore.getMetadata(libId)
}

function resetRouteStateFromQuery() {
  suppressSearchWatch = true
  search.value = typeof route.query.q === 'string' ? route.query.q : ''
  favOnly.value = route.query.fav === '1'
  void nextTick(() => {
    suppressSearchWatch = false
  })
  search.value = typeof route.query.q === 'string' ? route.query.q : ''
  favOnly.value = route.query.fav === '1'
  typeFilter.value = 'all'
  selectedGenre.value = null
  selectedYear.value = null
  letter.value = ''
  genreOptions.value = []
  yearOptions.value = []
  filtersRouteKey = ''
  metaLoadedRouteKey = ''
}

function scheduleSearchReload() {
  if (searchTimer) window.clearTimeout(searchTimer)
  requestGen += 1
  abortController(itemsCtrl)
  abortController(appendCtrl)
  itemsCtrl = null
  appendCtrl = null
  loadingMore.value = false
  loadMoreError.value = ''
  committed = null
  searchTimer = window.setTimeout(() => {
    searchTimer = undefined
    if (disposed) return
    reload()
  }, 260)
}

async function loadPage() {
  const gen = ++requestGen
  abortController(metaCtrl)
  abortController(filtersCtrl)
  abortController(itemsCtrl)
  abortController(appendCtrl)
  metaCtrl = null
  filtersCtrl = null
  itemsCtrl = null
  appendCtrl = null
  loadingMore.value = false
  loadMoreError.value = ''
  if (searchTimer) {
    window.clearTimeout(searchTimer)
    searchTimer = undefined
  }
  const token = currentRouteToken()
  const identity = captureApiIdentity()
  items.value = []
  total.value = 0
  hasMore.value = false
  loadError.value = ''
  metaError.value = ''
  loading.value = true
  committed = null
  clearMetaState(String(route.params.id || ''))

  const libId = String(route.params.id || '')
  const projection = resolveProjection(libId)
  // Bump metaGen only on an actual library switch or an explicit forced
  // refetch (retryMeta, or a resource-invalidation listener clearing
  // metaLoadedRouteKey) -- never merely because loadPage() itself was
  // re-invoked for a favorite/sort/filter change.
  if (metaGenLibId !== libId || metaForceRefresh) {
    metaGen += 1
    metaGenLibId = libId
  }
  const mgen = metaGen
  if (projection) {
    applyLibraryProjection(projection, libId, identity)
    metaLoadedRouteKey = token
  } else if (libId && libId !== 'all') {
    const ctrl = new AbortController()
    metaCtrl = ctrl
    try {
      const info = await apiFetchCached(`/emby/Items/${libId}`, {
        force: metaForceRefresh,
        ttlMs: 60000,
        signal: ctrl.signal,
        onUpdate: (fresh: any) => {
          if (disposed || !isMetaAlive(mgen) || !isIdentityCurrent(identity)) return
          const prevParentType = parentType.value
          const prevCollectionType = collectionType.value
          if (!applyItemMeta(fresh, libId, identity)) {
            evictApiCache(`/emby/Items/${libId}`)
            return
          }
          metaError.value = ''
          if (parentType.value !== prevParentType || collectionType.value !== prevCollectionType) {
            // The directory's effective type changed underneath us (e.g. a
            // background refresh corrected Folder -> an actual collection
            // type); the already-committed query/results reflect the OLD
            // type and must be redone from page 0.
            requestGen += 1
            abortController(itemsCtrl)
            abortController(appendCtrl)
            itemsCtrl = null
            appendCtrl = null
            loadingMore.value = false
            loadMoreError.value = ''
            committed = null
            void fetchFirstPage(requestGen, currentRouteToken(), identity)
          }
        },
        onError: (err) => {
          if (disposed || !isMetaAlive(mgen) || !isIdentityCurrent(identity)) return
          if (isAbortError(err) && !isTimeoutError(err)) return
          metaError.value = isForbiddenError(err)
            ? '无权查看该目录'
            : isTimeoutError(err)
              ? '目录信息加载超时，请检查网络后重试'
              : `目录信息加载失败：${(err as any)?.message || '请检查网络后重试'}`
        },
      })
      if (!isMetaAlive(mgen) || !isIdentityCurrent(identity)) return
      if (!applyItemMeta(info, libId, identity)) {
        evictApiCache(`/emby/Items/${libId}`)
        metaError.value = '目录信息无效，请重试'
        metaLoadedRouteKey = ''
        loading.value = false
        return
      }
      metaLoadedRouteKey = token
    } catch (e: any) {
      if (isAbortError(e) && !isTimeoutError(e)) return
      if (!isMetaAlive(mgen) || !isIdentityCurrent(identity)) return
      if (isForbiddenError(e)) {
        metaError.value = '无权查看该目录'
      } else if (isTimeoutError(e)) {
        metaError.value = '目录信息加载超时，请检查网络后重试'
      } else {
        metaError.value = `目录信息加载失败：${e?.message || '请检查网络后重试'}`
      }
      metaLoadedRouteKey = ''
      loading.value = false
      return
    } finally {
      if (metaCtrl === ctrl) metaCtrl = null
      metaForceRefresh = false
    }
  } else {
    applyDefaultMeta(libId)
    metaLoadedRouteKey = token
  }
  if (!isAlive(gen) || !isIdentityCurrent(identity)) return

  await fetchFirstPage(gen, token, identity)
}

async function retryMeta() {
  metaLoadedRouteKey = ''
  metaForceRefresh = true
  await loadPage()
}

function scheduleFiltersLoad(libId: string, identity: ApiIdentity, token: string) {
  if (disposed || token !== currentRouteToken() || !isIdentityCurrent(identity)) return
  const rev = getPathResourceRevision('/emby/Items/Filters')
  const key = `${identity.epoch}|${identity.userId}|${libId}|${rev}`
  if (filtersRouteKey === key) return
  // Do not wait for the caller; schedule after the first page has been committed.
  window.setTimeout(() => {
    if (disposed || !isIdentityCurrent(identity)) return
    void loadFilters(token, identity, libId)
  }, 0)
}

async function loadFilters(token: string, identity: ApiIdentity, libId: string) {
  if (disposed || token !== currentRouteToken() || !isIdentityCurrent(identity)) return
  const rev = getPathResourceRevision('/emby/Items/Filters')
  const key = `${identity.epoch}|${identity.userId}|${libId}|${rev}`
  if (filtersRouteKey === key && filtersRevision === rev) return
  abortController(filtersCtrl)
  const ctrl = new AbortController()
  filtersCtrl = ctrl
  const filterUrl =
    libId && libId !== 'all' && !libId.startsWith('vlib-')
      ? `/emby/Items/Filters?ParentId=${encodeURIComponent(libId)}`
      : '/emby/Items/Filters'
  try {
    const f = await apiFetchCached(filterUrl, {
      ttlMs: 60000,
      signal: ctrl.signal,
      onUpdate: (fresh: any) => {
        if (disposed || token !== currentRouteToken() || !isIdentityCurrent(identity)) return
        genreOptions.value = (fresh?.Genres || []).map((g: string) => ({ label: g, value: g }))
        yearOptions.value = (fresh?.Years || []).map((y: number) => ({ label: String(y), value: y }))
        filtersError.value = ''
      },
      onError: (err) => {
        if (disposed || token !== currentRouteToken() || !isIdentityCurrent(identity) || isAbortError(err)) return
        filtersError.value = isForbiddenError(err)
          ? '无权加载筛选条件'
          : '筛选条件刷新失败，可点击重试'
      },
    })
    if (disposed || token !== currentRouteToken() || filtersCtrl !== ctrl || !isIdentityCurrent(identity)) return
    genreOptions.value = (f?.Genres || []).map((g: string) => ({ label: g, value: g }))
    yearOptions.value = (f?.Years || []).map((y: number) => ({ label: String(y), value: y }))
    filtersRouteKey = key
    filtersRevision = rev
    filtersError.value = ''
  } catch (e) {
    if (isAbortError(e)) return
    if (isForbiddenError(e)) {
      filtersError.value = '无权加载筛选条件'
    } else {
      filtersError.value = '筛选条件加载失败，可点击重试'
    }
  } finally {
    if (filtersCtrl === ctrl) filtersCtrl = null
  }
}

async function retryFilters() {
  const libId = String(route.params.id || '')
  const identity = captureApiIdentity()
  const token = currentRouteToken()
  filtersRouteKey = ''
  filtersError.value = ''
  await loadFilters(token, identity, libId)
}

async function fetchFirstPage(gen: number, token: string, identity: ApiIdentity, force = false) {
  const uid = auth.user?.Id
  if (!uid || !isIdentityCurrent(identity)) {
    loading.value = false
    return
  }
  abortController(itemsCtrl)
  const ctrl = new AbortController()
  itemsCtrl = ctrl
  loading.value = true
  loadError.value = ''
  refreshError.value = ''
  hasAppendedPages = false
  firstPageCount = 0
  const params = buildQueryParams(0)
  const frozen = new URLSearchParams(params.toString())
  const url = `/emby/Users/${uid}/Items?${params.toString()}`
  const canUseCache = !search.value.trim() && sortBy.value !== 'Random' && !favOnly.value && !unplayedOnly.value
  const applyPage = async (res: any, isBackgroundUpdate = false) => {
    if (!isAlive(gen) || token !== currentRouteToken() || !isIdentityCurrent(identity)) return
    const freshItems: any[] = res?.Items || []
    const freshTotal = res?.TotalRecordCount ?? freshItems.length
    // An authoritative empty response (e.g. library access revoked or all items
    // removed) must always clear stale rows and abort any in-flight pagination.
    if (freshItems.length === 0 && freshTotal === 0) {
      abortController(appendCtrl)
      appendCtrl = null
      loadingMore.value = false
      loadMoreError.value = ''
      hasAppendedPages = false
      firstPageCount = 0
      items.value = []
      total.value = 0
      hasMore.value = false
      committed = { uid, params: frozen, routeToken: token }
      loading.value = false
      refreshError.value = ''
      scheduleFiltersLoad(String(route.params.id || ''), identity, token)
      return
    }
    if (isBackgroundUpdate && (hasAppendedPages || appendCtrl !== null)) {
      // Only patch page 1 in place when membership, page-1 length, and total
      // bounds are consistent; otherwise abort any in-flight append and freeze
      // pagination (committed=null, hasMore=false) so mixed-generation offsets
      // can never duplicate or skip items.
      const exactPrefixMatch =
        freshItems.length === firstPageCount &&
        items.value.length >= firstPageCount &&
        freshTotal >= items.value.length &&
        freshItems.every((it, idx) => it?.Id && items.value[idx]?.Id === it.Id)
      if (exactPrefixMatch) {
        items.value = [...freshItems, ...items.value.slice(firstPageCount)]
        total.value = freshTotal
        hasMore.value = items.value.length < freshTotal
        refreshError.value = ''
      } else {
        abortController(appendCtrl)
        appendCtrl = null
        loadingMore.value = false
        committed = null
        hasMore.value = false
        refreshError.value = '媒体库内容已更新，点击重试刷新查看最新列表'
      }
      return
    }
    items.value = freshItems
    firstPageCount = freshItems.length
    total.value = freshTotal
    hasMore.value = Boolean(res?.HasMore) || items.value.length < total.value
    committed = { uid, params: frozen, routeToken: token }
    loading.value = false
    refreshError.value = ''
    await nextTick()
    if (isAlive(gen) && token === currentRouteToken() && isIdentityCurrent(identity) && observer && sentinelRef.value) {
      observer.observe(sentinelRef.value)
    }
    // Schedule filters after a successful current first batch; independent failures stay retryable.
    scheduleFiltersLoad(String(route.params.id || ''), identity, token)
  }
  try {
    const res = canUseCache
      ? await apiFetchCached(url, {
          ttlMs: 30000,
          force,
          signal: ctrl.signal,
          onUpdate: (fresh) => {
            void applyPage(fresh, true)
          },
          onError: (err) => {
            if (!isAlive(gen) || token !== currentRouteToken() || !isIdentityCurrent(identity) || isAbortError(err)) {
              return
            }
            if (isForbiddenError(err)) {
              // Evict all cached sort/filter variants for this user's Items so
              // switching tabs cannot resurrect forbidden cached pages.
              evictApiCache(`/emby/Users/${uid}/Items`)
              abortController(appendCtrl)
              appendCtrl = null
              loadingMore.value = false
              hasAppendedPages = false
              firstPageCount = 0
              items.value = []
              total.value = 0
              hasMore.value = false
              committed = null
              loadError.value = '无权查看该媒体库内容'
              refreshError.value = ''
              return
            }
            refreshError.value = `媒体库内容刷新失败：${(err as any)?.message || '请稍后重试'}`
          },
        })
      : await apiFetch(url, { signal: ctrl.signal })
    await applyPage(res, false)
  } catch (e: any) {
    if (isAbortError(e) || !isAlive(gen) || token !== currentRouteToken() || !isIdentityCurrent(identity)) return
    if (isForbiddenError(e)) {
      evictApiCache(`/emby/Users/${uid}/Items`)
      items.value = []
      total.value = 0
      hasMore.value = false
      loadError.value = '无权查看该媒体库内容'
    } else {
      items.value = []
      total.value = 0
      hasMore.value = false
      loadError.value = e?.message || '网络请求失败，请检查服务器是否可访问。'
    }
  } finally {
    if (itemsCtrl === ctrl) itemsCtrl = null
    if (isAlive(gen)) loading.value = false
  }
}

function reload(force: unknown = false) {
  const forceRefresh = force === true
  if (disposed) return
  if (searchTimer) {
    window.clearTimeout(searchTimer)
    searchTimer = undefined
  }
  committed = null
  hasAppendedPages = false
  const token = currentRouteToken()
  if (metaLoadedRouteKey !== token) {
    void loadPage()
    return
  }
  const gen = ++requestGen
  abortController(itemsCtrl)
  abortController(appendCtrl)
  itemsCtrl = null
  appendCtrl = null
  loadingMore.value = false
  loadMoreError.value = ''
  refreshError.value = ''
  const identity = captureApiIdentity()
  void fetchFirstPage(gen, token, identity, forceRefresh)
}

async function loadMore() {
  const uid = auth.user?.Id
  if (disposed || !uid || loading.value || loadingMore.value || !hasMore.value) return
  const snapshot = committed
  if (!snapshot || snapshot.routeToken !== currentRouteToken() || snapshot.uid !== uid) return
  const identity = captureApiIdentity()
  const gen = requestGen
  abortController(appendCtrl)
  const ctrl = new AbortController()
  appendCtrl = ctrl
  loadingMore.value = true
  loadMoreError.value = ''
  try {
    const params = new URLSearchParams(snapshot.params.toString())
    params.set('StartIndex', String(items.value.length))
    const res = await apiFetch(`/emby/Users/${uid}/Items?${params.toString()}`, { signal: ctrl.signal })
    if (!isAlive(gen) || snapshot.routeToken !== currentRouteToken() || !isIdentityCurrent(identity) || committed !== snapshot) return
    const next = res?.Items || []
    if (next.length > 0) hasAppendedPages = true
    items.value = [...items.value, ...next]
    total.value = res?.TotalRecordCount ?? items.value.length
    hasMore.value = next.length > 0 && (Boolean(res?.HasMore) || items.value.length < total.value)
  } catch (e) {
    if (isAbortError(e) || !isAlive(gen) || !isIdentityCurrent(identity)) return
    if (isForbiddenError(e)) {
      // Resource-level 403 on the continuation: stop offering further
      // pagination for this now-rejected scope and purge the cache so a
      // later retry can't silently serve the forbidden page back.
      hasMore.value = false
      evictApiCache(`/emby/Users/${uid}/Items`)
      loadMoreError.value = '无权查看该媒体库内容'
    } else {
      loadMoreError.value = `加载更多失败：${(e as any)?.message || '请重试'}`
    }
  } finally {
    if (appendCtrl === ctrl) appendCtrl = null
    if (isAlive(gen)) loadingMore.value = false
  }
}

function goParent() {
  const target = parentBackId.value || parentLibraryId.value
  if (!target) return
  router.push({ name: 'library', params: { id: target } })
}

function toggleSortOrder() {
  sortOrder.value = sortOrder.value === 'Descending' ? 'Ascending' : 'Descending'
  reload()
}

function selectType(val: string) {
  typeFilter.value = val
  reload()
}

function toggleFav() {
  favOnly.value = !favOnly.value
  reload()
}

function toggleUnplayed() {
  unplayedOnly.value = !unplayedOnly.value
  reload()
}

function selectLetter(ch: string) {
  letter.value = ch
  if (ch && sortBy.value !== 'SortName') {
    sortBy.value = 'SortName'
    sortOrder.value = 'Ascending'
  }
  reload()
}

function resetFilters() {
  if (searchTimer) {
    window.clearTimeout(searchTimer)
    searchTimer = undefined
  }
  suppressSearchWatch = true
  search.value = ''
  favOnly.value = false
  unplayedOnly.value = false
  typeFilter.value = 'all'
  selectedGenre.value = null
  selectedYear.value = null
  letter.value = ''
  sortBy.value = 'DateCreated'
  sortOrder.value = 'Descending'
  void nextTick(() => {
    suppressSearchWatch = false
  })
  reload()
}

watch(search, () => {
  if (suppressSearchWatch) return
  // Input change immediately freezes append using the immutable committed snapshot.
  scheduleSearchReload()
})

watch(
  () => [route.params.id, route.query.q, route.query.fav],
  () => {
    if (disposed) return
    if (searchTimer) {
      window.clearTimeout(searchTimer)
      searchTimer = undefined
    }
    resetRouteStateFromQuery()
    void loadPage()
  },
)

watch(
  () => [auth.user?.Id, auth.identityGen],
  () => {
    if (disposed) return
    requestGen += 1
    abortController(metaCtrl)
    abortController(filtersCtrl)
    abortController(itemsCtrl)
    abortController(appendCtrl)
    items.value = []
    total.value = 0
    hasMore.value = false
    metaLoadedRouteKey = ''
    filtersRouteKey = ''
    committed = null
    void loadPage()
  },
)

function onForbiddenResourceEvent(e: Event) {
  const detail = (e as CustomEvent<{ path?: string }>)?.detail
  const path = detail?.path || ''
  if (!path) return
  const libId = String(route.params.id || '')
  const uid = auth.user?.Id || ''
  let pathname: string
  let parentId = ''
  let isFiltersPath: boolean
  try {
    const url = new URL(path, 'http://internal')
    pathname = url.pathname
    parentId = url.searchParams.get('ParentId') || ''
    isFiltersPath =
      pathname === '/emby/Items/Filters' ||
      (Boolean(uid) && pathname === `/emby/Users/${uid}/Items/Filters`)
  } catch {
    pathname = path
    isFiltersPath = path.includes('/Filters')
  }
  const isCurrentUserItemsPath = Boolean(uid) && pathname === `/emby/Users/${uid}/Items`
  const matchesCurrentLibrary = !libId || libId === 'all' ? !parentId : parentId === libId
  const isCurrentDetailPath =
    Boolean(libId && libId !== 'all') &&
    (pathname === `/emby/Items/${libId}` ||
      (Boolean(uid) && pathname === `/emby/Users/${uid}/Items/${libId}`))
  // Only the currently viewed list or its directory detail may be cancelled
  // by a 403. Sidebar Views and Filters rejections only affect their own keys.
  const affectsCurrentList = !isFiltersPath && isCurrentUserItemsPath && matchesCurrentLibrary
  const affectsCurrentDetail = !isFiltersPath && isCurrentDetailPath
  const affectsCurrentFilters =
    isFiltersPath && (!parentId || !libId || libId === 'all' || parentId === libId)

  if (affectsCurrentList) {
    // Evict ALL cached sort/filter variants for this user's Items synchronously
    // BEFORE aborting itemsCtrl (aborting causes fetchFirstPage to exit via
    // AbortError before its catch block can run).
    if (uid) evictApiCache(`/emby/Users/${uid}/Items`)
    items.value = []
    total.value = 0
    hasMore.value = false
    loading.value = false
    loadingMore.value = false
    loadMoreError.value = ''
    hasAppendedPages = false
    firstPageCount = 0
    committed = null
    loadError.value = '无权查看该媒体库内容'
    abortController(itemsCtrl)
    abortController(appendCtrl)
    itemsCtrl = null
    appendCtrl = null
  }
  if (affectsCurrentDetail) {
    metaLoadedRouteKey = ''
    metaError.value = '无权查看该目录'
    loading.value = false
    abortController(metaCtrl)
    metaCtrl = null
  }
  if (affectsCurrentFilters) {
    filtersRouteKey = ''
    filtersError.value = '无权加载筛选条件'
    abortController(filtersCtrl)
    filtersCtrl = null
  }
  // Exact-key eviction only; a sidebar/other-scope 403 must not abort an
  // unrelated in-flight directory detail or list request.
  evictApiCacheExact(path)
}

onMounted(() => {
  resetRouteStateFromQuery()
  if (typeof IntersectionObserver !== 'undefined') {
    observer = new IntersectionObserver(
      (entries) => {
        if (disposed) return
        if (entries.some((e) => e.isIntersecting)) {
          void loadMore()
        }
      },
      { rootMargin: '320px' },
    )
    if (sentinelRef.value) observer.observe(sentinelRef.value)
  }
  unsubscribeInvalidation = onResourceInvalidated((detail) => {
    const prefixes = detail?.prefixes || []
    const libId = String(route.params.id || '')
    const affectsItems = prefixes.some(
      (p) =>
        !p ||
        prefixOverlaps(p, '/emby/Users/') ||
        prefixOverlaps(p, '/emby/Items'),
    )
    const affectsFilters = prefixes.some((p) => !p || prefixOverlaps(p, '/emby/Items/Filters'))
    if (!affectsItems && !affectsFilters) return
    if (affectsFilters) filtersRouteKey = ''
    if (affectsItems) viewsStore.invalidateMetadata()
    if (metaLoadedRouteKey === currentRouteToken() && libId && libId !== 'all') {
      // Re-fetch metadata + first page + filters for the current scope.
      metaLoadedRouteKey = ''
      void loadPage()
    } else {
      void reload()
    }
  })
  void loadPage()
  window.addEventListener('emby-lite:resource-forbidden', onForbiddenResourceEvent)
})

watch(sentinelRef, (el, prev) => {
  if (disposed) return
  if (prev && observer) observer.unobserve(prev)
  if (el && observer) observer.observe(el)
})

onBeforeUnmount(() => {
  disposed = true
  requestGen += 1
  if (searchTimer) {
    window.clearTimeout(searchTimer)
    searchTimer = undefined
  }
  abortController(metaCtrl)
  abortController(filtersCtrl)
  abortController(itemsCtrl)
  abortController(appendCtrl)
  metaCtrl = null
  filtersCtrl = null
  itemsCtrl = null
  appendCtrl = null
  unsubscribeInvalidation?.()
  window.removeEventListener('emby-lite:resource-forbidden', onForbiddenResourceEvent)
  unsubscribeInvalidation = null
  observer?.disconnect()
  observer = null
})
</script>

<style scoped>
.filter-chip {
  padding: 0.3rem 0.75rem;
  border-radius: 0.5rem;
  font-size: 12px;
  font-weight: 500;
  background: var(--surface);
  border: 1px solid var(--border);
  color: var(--text-secondary);
  cursor: pointer;
  transition: background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
  min-height: 30px;
}
.filter-chip:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}
.filter-chip-active {
  background: var(--accent-soft);
  color: var(--accent);
  border-color: var(--accent);
}
.alpha-pill {
  padding: 0.2rem 0.55rem;
  border-radius: 0.375rem;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-muted);
  flex-shrink: 0;
  transition: background-color 0.15s ease, color 0.15s ease;
  min-width: 28px;
  min-height: 28px;
}
.alpha-pill:hover {
  color: var(--text-primary);
  background: var(--surface-hover);
}
.alpha-pill-active {
  background: var(--accent);
  color: #ffffff;
}
</style>
