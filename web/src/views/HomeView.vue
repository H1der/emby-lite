<template>
  <div class="space-y-6 sm:space-y-8">
    <!-- Loading skeleton -->
    <template v-if="initialLoading">
      <div class="rounded-xl border border-[var(--border)] h-56 sm:h-72 lg:h-80 skeleton-shimmer"></div>
      <div class="space-y-3">
        <div class="h-5 w-32 rounded skeleton-shimmer"></div>
        <div class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5 3xl:grid-cols-6 gap-3 sm:gap-4">
          <div v-for="i in 5" :key="i" class="aspect-[16/10] rounded-xl skeleton-shimmer"></div>
        </div>
      </div>
      <div class="space-y-3">
        <div class="h-5 w-28 rounded skeleton-shimmer"></div>
        <div class="flex gap-4 overflow-hidden">
          <div v-for="i in 5" :key="i" class="w-64 sm:w-72 shrink-0 rounded-xl border border-[var(--border)] p-1.5">
            <div class="aspect-video rounded-lg skeleton-shimmer"></div>
            <div class="px-1.5 pt-2 pb-1 space-y-1.5">
              <div class="h-3 w-4/5 rounded skeleton-shimmer"></div>
              <div class="h-2.5 w-1/2 rounded skeleton-shimmer"></div>
            </div>
          </div>
        </div>
      </div>
    </template>

    <!-- Hard failure: never disguise a failed request as an empty library -->
    <StateBlock
      v-else-if="hardError"
      kind="error"
      title="首页数据加载失败"
      :description="primaryError"
      class="my-16"
    >
      <n-button type="primary" :loading="retrying" @click="retryLoad">重试</n-button>
    </StateBlock>
    <template v-else>
      <div
        v-if="primaryError"
        class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--surface)] px-4 py-2.5 text-xs text-ink-secondary"
        role="status"
      >
        <span>首页部分内容刷新失败：{{ primaryError }}</span>
        <n-button size="small" secondary :loading="primaryRetrying" @click="retryLoad">重试</n-button>
      </div>
      <div
        v-if="secondaryError"
        class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--surface)] px-4 py-2.5 text-xs text-ink-secondary"
        role="status"
      >
        <span>继续观看与统计加载失败：{{ secondaryError }}</span>
        <n-button size="small" secondary :loading="secondaryRetrying" @click="retrySecondary">重试</n-button>
      </div>
      <!-- Hero -->
      <section
        v-if="currentHero"
        class="relative rounded-xl overflow-hidden border border-[var(--border)] min-h-[220px] sm:min-h-[280px] lg:min-h-[340px] flex items-end group"
        @mouseenter="heroPaused = true"
        @mouseleave="heroPaused = false"
      >
        <img
          v-if="heroBackdropUrl"
          :key="currentHero.Id"
          :src="heroBackdropUrl"
          :alt="currentHero.Name"
          class="absolute inset-0 w-full h-full object-cover object-center transition-transform duration-700 group-hover:scale-[1.02]"
        />
        <div v-else class="absolute inset-0" style="background: linear-gradient(135deg, #0c4a6e 0%, #1e1b4b 50%, #134e4a 100%)" aria-hidden="true"></div>

        <div class="absolute inset-0 bg-gradient-to-r from-black/85 via-black/55 to-black/15" aria-hidden="true"></div>
        <div class="absolute inset-0 bg-gradient-to-t from-black/80 via-transparent to-transparent" aria-hidden="true"></div>

        <div class="relative z-10 w-full p-4 sm:p-6 lg:p-8 flex flex-col md:flex-row md:items-end justify-between gap-5">
          <div class="max-w-2xl space-y-2.5">
            <div class="flex flex-wrap items-center gap-2">
              <span class="px-2 py-0.5 rounded text-[11px] font-semibold text-white border border-white/30">
                {{ currentHero.Type === 'Series' ? '精选剧集' : '精选电影' }}
              </span>
              <span
                v-if="currentHero.CommunityRating"
                class="px-2 py-0.5 rounded text-[11px] font-bold" style="color: #000; background: #fbbf24"
              >
                ★ {{ Number(currentHero.CommunityRating).toFixed(1) }}
              </span>
              <span v-if="currentHero.ProductionYear" class="text-xs text-white/80 font-medium">
                {{ currentHero.ProductionYear }}
              </span>
              <span
                v-for="g in (currentHero.Genres || []).slice(0, 3)"
                :key="g"
                class="px-2 py-0.5 rounded text-[11px] text-white/90 border border-white/25"
              >
                {{ g }}
              </span>
            </div>

            <h1 class="text-xl sm:text-2xl lg:text-3xl font-bold text-white tracking-tight leading-tight">
              {{ currentHero.Name }}
            </h1>

            <p v-if="currentHero.Overview" class="text-xs sm:text-sm text-white/85 line-clamp-2 sm:line-clamp-3 leading-relaxed">
              {{ currentHero.Overview }}
            </p>

            <div class="flex flex-wrap items-center gap-2 pt-1">
              <n-button type="primary" size="large" @click="openHeroPrimary">
                <template #icon>
                  <IconPlay class="w-4 h-4" aria-hidden="true" />
                </template>
                {{ currentHero.Type === 'Movie' ? '立即播放' : '查看剧集' }}
              </n-button>
            </div>
          </div>

          <!-- Carousel controls -->
          <div v-if="featured.length > 1" class="flex items-center gap-2 self-end">
            <n-button circle size="small" quaternary aria-label="上一部精选" @click="stepHero(-1)">
              <template #icon><IconChevronLeft class="w-4 h-4" aria-hidden="true" /></template>
            </n-button>
            <div class="flex items-center gap-1.5" role="tablist" aria-label="精选轮播">
              <button
                v-for="(item, idx) in featured"
                :key="item.Id"
                type="button"
                role="tab"
                :aria-selected="idx === heroIndex"
                :aria-label="`第 ${idx + 1} 部：${item.Name}`"
                class="h-1.5 rounded-full transition-all duration-300"
                :class="idx === heroIndex ? 'w-6 bg-white' : 'w-1.5 bg-white/45 hover:bg-white/75'"
                @click="heroIndex = idx"
              ></button>
            </div>
            <n-button circle size="small" quaternary aria-label="下一部精选" @click="stepHero(1)">
              <template #icon><IconChevronRight class="w-4 h-4" aria-hidden="true" /></template>
            </n-button>
          </div>
        </div>
      </section>

      <!-- Libraries -->
      <section class="space-y-3">
        <SectionHeader title="我的媒体库">
          <template #meta>
            <div v-if="counts && (counts.MovieCount || counts.SeriesCount)" class="hidden sm:flex items-center gap-1.5 text-xs text-ink-muted">
              <span class="px-2 py-0.5 rounded glass-pill">{{ counts.MovieCount || 0 }} 部电影</span>
              <span class="px-2 py-0.5 rounded glass-pill">{{ counts.SeriesCount || 0 }} 部剧集</span>
            </div>
          </template>
          <n-button size="small" quaternary @click="showHomeSettings = true">
            <template #icon><IconSettings class="w-4 h-4" aria-hidden="true" /></template>
            主屏幕设置
          </n-button>
          <router-link v-if="auth.isAdmin" to="/admin/media/libraries">
            <n-button size="small" quaternary type="primary">管理媒体库</n-button>
          </router-link>
        </SectionHeader>

        <StateBlock
          v-if="views.length === 0"
          title="暂无展示项"
          description="当前「我的媒体库」没有可展示的库，可在主屏幕设置中调整显示，或前往后台新建媒体库。"
        >
          <n-button secondary @click="showHomeSettings = true">主屏幕设置</n-button>
          <n-button v-if="auth.isAdmin" type="primary" @click="router.push('/admin/media/libraries')">
            前往后台新建媒体库
          </n-button>
        </StateBlock>

        <div v-else class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5 3xl:grid-cols-6 4xl:grid-cols-8 gap-3 sm:gap-4">
          <LibraryCard v-for="lib in views" :key="lib.Id" :lib="lib" />
        </div>
      </section>

      <!-- Continue watching (secondary section; does not block library cards) -->
      <section v-if="secondaryLoading && mergedResumeItems.length === 0" class="space-y-3" aria-hidden="true">
        <div class="h-5 w-28 rounded skeleton-shimmer"></div>
        <div class="flex gap-4 overflow-hidden">
          <div v-for="i in 4" :key="i" class="w-64 sm:w-72 shrink-0 rounded-xl border border-[var(--border)] p-1.5">
            <div class="aspect-video rounded-lg skeleton-shimmer"></div>
            <div class="px-1.5 pt-2 pb-1 space-y-1.5">
              <div class="h-3 w-4/5 rounded skeleton-shimmer"></div>
              <div class="h-2.5 w-1/2 rounded skeleton-shimmer"></div>
            </div>
          </div>
        </div>
      </section>
      <section v-if="mergedResumeItems.length > 0" class="space-y-3">
        <SectionHeader title="继续观看">
          <n-button circle size="small" quaternary aria-label="向左滚动" @click="scrollRail(resumeRailRef, -420)">
            <template #icon><IconChevronLeft class="w-4 h-4" aria-hidden="true" /></template>
          </n-button>
          <n-button circle size="small" quaternary aria-label="向右滚动" @click="scrollRail(resumeRailRef, 420)">
            <template #icon><IconChevronRight class="w-4 h-4" aria-hidden="true" /></template>
          </n-button>
        </SectionHeader>
        <div ref="resumeRailRef" class="glass-rail">
          <div v-for="item in mergedResumeItems" :key="item.Id" class="w-60 sm:w-72 lg:w-80 shrink-0 snap-start">
            <WideCard :item="item" />
          </div>
        </div>
      </section>

      <!-- Latest -->
      <section class="space-y-3">
        <SectionHeader title="最近添加">
          <router-link :to="{ name: 'library', params: { id: 'all' } }">
            <n-button size="small" quaternary type="primary">浏览全部</n-button>
          </router-link>
        </SectionHeader>

        <StateBlock
          v-if="latestItems.length === 0"
          title="暂无媒体内容"
          description="扫描媒体库后，最近入库的影片会显示在这里。"
        />
        <div v-else class="poster-grid">
          <PosterCard v-for="item in latestItems" :key="item.Id" :item="item" />
        </div>
      </section>
    </template>

    <HomeScreenSettingsModal v-model:show="showHomeSettings" />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton } from 'naive-ui'
import IconChevronLeft from '~icons/lucide/chevron-left'
import IconChevronRight from '~icons/lucide/chevron-right'
import IconPlay from '~icons/lucide/play'
import IconSettings from '~icons/lucide/settings'
import {
  apiFetchCached,
  captureApiIdentity,
  getCachedData,
  isAbortError,
  isForbiddenError,
  itemImageUrl,
  onResourceInvalidated,
  evictApiCacheExact,
  type ApiIdentity,
} from '../api/client'
import { useAuthStore } from '../stores/auth'
import { useLibraryViewsStore } from '../stores/libraryViews'
import PosterCard from '../components/PosterCard.vue'
import WideCard from '../components/WideCard.vue'
import LibraryCard from '../components/LibraryCard.vue'
import SectionHeader from '../components/SectionHeader.vue'
import StateBlock from '../components/StateBlock.vue'
import HomeScreenSettingsModal from '../components/HomeScreenSettingsModal.vue'

interface WebHomePayload {
  views?: any[]
  resume?: any[]
  next_up?: any[]
  latest?: any[]
  featured?: any[]
  counts?: { MovieCount?: number; SeriesCount?: number; EpisodeCount?: number }
}

const PRIMARY_HOME_URL = '/api/web/home?sections=views,latest,featured'
const SECONDARY_HOME_URL = '/api/web/home?sections=resume,counts,next_up'

const auth = useAuthStore()
const viewsStore = useLibraryViewsStore()
const router = useRouter()

const views = ref<any[]>([])
const resumeItems = ref<any[]>([])
const nextUpItems = ref<any[]>([])
const latestItems = ref<any[]>([])
const featured = ref<any[]>([])
const counts = ref<WebHomePayload['counts'] | null>(null)

const primaryLoading = ref(true)
const primaryError = ref('')
const primaryRetrying = ref(false)
const secondaryLoading = ref(true)
const secondaryError = ref('')
const secondaryRetrying = ref(false)
const showHomeSettings = ref(false)

const heroIndex = ref(0)
const heroPaused = ref(false)
let heroTimer: number | undefined
const resumeRailRef = ref<HTMLElement | null>(null)

let disposed = false
let refreshGen = 0
let primaryGen = 0
let secondaryGen = 0
let primaryAbort: AbortController | null = null
let secondaryAbort: AbortController | null = null
let secondarySeeded = false
let hadCachedPrimary = false
let hadCachedSecondary = false
let combinedMode = false
let unsubscribeInvalidation: (() => void) | null = null

const prefersReducedMotion =
  typeof window !== 'undefined' && window.matchMedia
    ? window.matchMedia('(prefers-reduced-motion: reduce)').matches
    : false

const mergedResumeItems = computed(() =>
  resumeItems.value.length > 0 ? resumeItems.value : nextUpItems.value,
)

const currentHero = computed(() => featured.value[heroIndex.value] || null)

const heroBackdropUrl = computed(() => {
  const it = currentHero.value
  if (!it) return ''
  const bgs = it.BackdropImageTags
  if (Array.isArray(bgs) && bgs.length > 0) return itemImageUrl(it.Id, 'Backdrop', bgs[0], 1440)
  if (it.ImageTags?.Primary) return itemImageUrl(it.Id, 'Primary', it.ImageTags.Primary, 900)
  return ''
})

const initialLoading = computed(
  () =>
    primaryLoading.value &&
    views.value.length === 0 &&
    latestItems.value.length === 0 &&
    featured.value.length === 0,
)

const hardError = computed(
  () =>
    !primaryLoading.value &&
    Boolean(primaryError.value) &&
    views.value.length === 0 &&
    latestItems.value.length === 0 &&
    featured.value.length === 0,
)

const retrying = computed(() => primaryRetrying.value || secondaryRetrying.value)

function hasOwn(obj: any, key: string): boolean {
  return Boolean(obj && typeof obj === 'object' && Object.prototype.hasOwnProperty.call(obj, key))
}

function applyPrimaryFields(data: WebHomePayload | null | undefined, identity: ApiIdentity) {
  if (!data || typeof data !== 'object') return
  if (hasOwn(data, 'views')) {
    views.value = Array.isArray(data.views) ? data.views : []
    viewsStore.applyHomeViews(views.value, identity)
  }
  if (hasOwn(data, 'latest')) {
    latestItems.value = Array.isArray(data.latest) ? data.latest : []
  }
  if (hasOwn(data, 'featured')) {
    featured.value = Array.isArray(data.featured) ? data.featured : []
    if (heroIndex.value >= featured.value.length) heroIndex.value = 0
  }
}

function applySecondaryFields(data: WebHomePayload | null | undefined) {
  if (!data || typeof data !== 'object') return
  if (hasOwn(data, 'resume')) {
    resumeItems.value = Array.isArray(data.resume) ? data.resume : []
  }
  if (hasOwn(data, 'next_up')) {
    nextUpItems.value = Array.isArray(data.next_up) ? data.next_up : []
  }
  if (hasOwn(data, 'counts')) {
    counts.value = data.counts || null
  }
  if (
    hasOwn(data, 'resume') ||
    hasOwn(data, 'next_up') ||
    hasOwn(data, 'counts')
  ) {
    secondarySeeded = true
    secondaryLoading.value = false
  }
}

function applyCombinedPayload(
  data: WebHomePayload | null | undefined,
  identity: ApiIdentity,
  gen: number,
  targetRefreshGen: number,
) {
  if (!data || typeof data !== 'object') return
  if (disposed || gen !== refreshGen || targetRefreshGen !== refreshGen) return
  if (identity.epoch !== captureApiIdentity().epoch) return
  applyPrimaryFields(data, identity)
  applySecondaryFields(data)
  primaryLoading.value = false
  secondaryLoading.value = false
  if (hasOwn(data, 'views') || hasOwn(data, 'latest') || hasOwn(data, 'featured')) {
    primaryError.value = ''
  }
  if (hasOwn(data, 'resume') || hasOwn(data, 'next_up') || hasOwn(data, 'counts')) {
    secondaryError.value = ''
  }
}

function stepHero(delta: number) {
  if (featured.value.length <= 1) return
  heroIndex.value = (heroIndex.value + delta + featured.value.length) % featured.value.length
}

function openHeroPrimary() {
  const hero = currentHero.value
  if (!hero) return
  router.push(
    hero.Type === 'Movie'
      ? { name: 'play', params: { id: hero.Id } }
      : { name: 'item', params: { id: hero.Id } },
  )
}

function scrollRail(el: HTMLElement | null, delta: number) {
  el?.scrollBy({ left: delta, behavior: prefersReducedMotion ? 'auto' : 'smooth' })
}

function abortControllers() {
  primaryAbort?.abort()
  secondaryAbort?.abort()
  primaryAbort = null
  secondaryAbort = null
}

function useCombinedHome(force: boolean, gen: number, identity: ApiIdentity): Promise<void> {
  combinedMode = true
  primaryAbort?.abort()
  secondaryAbort?.abort()
  const controller = new AbortController()
  primaryAbort = controller
  secondaryAbort = controller

  const applyFromCaller = (payload: WebHomePayload, sourceGen: number) => {
    applyCombinedPayload(payload, identity, gen, sourceGen)
  }

  const run = async () => {
    try {
      const payload = await apiFetchCached<WebHomePayload>('/api/web/home', {
        ttlMs: 15000,
        force,
        signal: controller.signal,
        onUpdate: (fresh) => applyFromCaller(fresh, gen),
        onError: (err) => {
          if (disposed || gen !== refreshGen || isAbortError(err)) return
          const message = isForbiddenError(err)
            ? '无权访问首页内容'
            : `首页刷新失败：${(err as any)?.message || '请稍后重试'}`
          if (views.value.length === 0 && latestItems.value.length === 0 && featured.value.length === 0) {
            primaryError.value = message
          } else if (resumeItems.value.length === 0 && nextUpItems.value.length === 0) {
            secondaryError.value = message
          }
        },
      })
      if (disposed || gen !== refreshGen || controller.signal.aborted) return
      applyCombinedPayload(payload, identity, gen, gen)
      if (force) {
        primaryError.value = ''
        secondaryError.value = ''
      }
      primaryLoading.value = false
      secondaryLoading.value = false
    } catch (e: any) {
      if (disposed || gen !== refreshGen || isAbortError(e)) return
      primaryError.value = isForbiddenError(e)
        ? '无权访问首页内容'
        : `首页数据加载失败：${e?.message || '网络请求失败，请检查服务器是否可访问。'}`
      secondaryError.value = primaryError.value
      primaryLoading.value = false
      secondaryLoading.value = false
    } finally {
      if (gen === refreshGen) {
        primaryRetrying.value = false
        secondaryRetrying.value = false
      }
    }
  }
  return run()
}

async function loadPrimary(force = false) {
  if (disposed) return
  if (combinedMode) {
    const gen = ++refreshGen
    await useCombinedHome(force, gen, captureApiIdentity())
    return
  }
  const gen = ++primaryGen
  const refreshAtStart = refreshGen
  const identity = captureApiIdentity()
  primaryAbort?.abort()
  const controller = new AbortController()
  primaryAbort = controller
  if (!force && !hadCachedPrimary && views.value.length === 0 && latestItems.value.length === 0 && featured.value.length === 0) {
    primaryLoading.value = true
  }
  primaryError.value = ''
  if (force) primaryRetrying.value = true
  const isStale = () =>
    disposed ||
    gen !== primaryGen ||
    refreshAtStart !== refreshGen ||
    !identity.epoch ||
    identity.epoch !== captureApiIdentity().epoch

  try {
    let data: WebHomePayload | null = null
    let sectionsUnsupported = false
    try {
      data = await apiFetchCached<WebHomePayload>(PRIMARY_HOME_URL, {
        ttlMs: 15000,
        force,
        signal: controller.signal,
        onUpdate: (updated) => {
          if (isStale()) return
          applyPrimaryFields(updated, identity)
          primaryLoading.value = false
          primaryError.value = ''
        },
        onError: (err) => {
          if (isStale() || isAbortError(err)) return
          primaryError.value = isForbiddenError(err)
            ? '无权访问首页内容'
            : `首页部分内容刷新失败：${(err as any)?.message || '请稍后重试'}`
        },
      })
    } catch (e: any) {
      if (isAbortError(e) || isStale()) return
      if ((e as any)?.status === 400 || (e as any)?.status === 404) {
        sectionsUnsupported = true
      } else if (isForbiddenError(e)) {
        // 403 means genuinely forbidden, not "sections unsupported": never
        // fall back to the unsectioned /api/web/home for this. Surface it
        // and clear the rejected private fields so stale/forbidden data
        // cannot linger.
        views.value = []
        latestItems.value = []
        featured.value = []
        viewsStore.reset()
        primaryError.value = '无权访问首页内容'
        primaryLoading.value = false
        return
      } else {
        // 5xx / network: isolate views first with a bounded request.
        primaryError.value = e?.message || '首页主段加载失败'
        try {
          const viewsOnly = await apiFetchCached<WebHomePayload>('/api/web/home?sections=views', {
            ttlMs: 15000,
            force: true,
            signal: controller.signal,
          })
          if (isStale()) return
          applyPrimaryFields(viewsOnly, identity)
          primaryLoading.value = false
          return
        } catch (viewsErr: any) {
          if (isAbortError(viewsErr) || isStale()) return
          if (isForbiddenError(viewsErr)) {
            views.value = []
            latestItems.value = []
            featured.value = []
            viewsStore.reset()
            primaryError.value = '无权访问首页内容'
            primaryLoading.value = false
            return
          }
          if ((viewsErr as any)?.status !== 400 && (viewsErr as any)?.status !== 404) {
            // Still a transient failure, not an unsupported-param signal;
            // report it and let the caller retry instead of silently
            // escalating to a combined-home fallback.
            primaryError.value = viewsErr?.message || '首页主段加载失败'
            primaryLoading.value = false
            return
          }
          // continue to combined fallback below only for a genuine
          // unsupported-sections-param signal
        }
        sectionsUnsupported = true
      }
    }
    if (sectionsUnsupported) {
      if (isStale()) return
      // Older server: reject/ignore sections → switch every component to ONE shared full payload.
      await useCombinedHome(true, refreshGen, identity)
      return
    }
    if (isStale() || !data) return
    // Older servers that ignore the sections query return all fields in the
    // primary response. Detect that and share this single full payload instead
    // of keeping a second parallel full request alive.
    if (hasOwn(data, 'resume') || hasOwn(data, 'next_up') || hasOwn(data, 'counts')) {
      combinedMode = true
      secondaryGen += 1
      secondaryAbort?.abort()
      applyPrimaryFields(data, identity)
      applySecondaryFields(data)
      primaryLoading.value = false
      secondaryLoading.value = false
      primaryError.value = ''
      secondaryError.value = ''
      return
    }
    applyPrimaryFields(data, identity)
    primaryLoading.value = false
    primaryError.value = ''
  } catch (e: any) {
    if (isAbortError(e) || isStale()) return
    primaryError.value = isForbiddenError(e)
      ? '无权访问首页内容'
      : `首页主段加载失败：${e?.message || '网络请求失败，请检查服务器是否可访问。'}`
    primaryLoading.value = false
  } finally {
    if (gen === primaryGen) primaryRetrying.value = false
  }
}

async function loadSecondary(force = false) {
  if (disposed) return
  if (combinedMode) {
    if (!force) {
      // The shared combined payload already covers secondary fields.
      return
    }
    // A user-initiated retry in combined mode must actually retry via the
    // single shared request, not silently no-op.
    const combinedGen = ++refreshGen
    secondaryRetrying.value = true
    try {
      await useCombinedHome(true, combinedGen, captureApiIdentity())
    } finally {
      if (combinedGen === refreshGen) secondaryRetrying.value = false
    }
    return
  }
  const gen = ++secondaryGen
  const refreshAtStart = refreshGen
  const identity = captureApiIdentity()
  secondaryAbort?.abort()
  const controller = new AbortController()
  secondaryAbort = controller
  if (
    !force &&
    !hadCachedSecondary &&
    !secondarySeeded &&
    resumeItems.value.length === 0 &&
    nextUpItems.value.length === 0 &&
    counts.value === null
  ) {
    secondaryLoading.value = true
  }
  secondaryError.value = ''
  if (force) secondaryRetrying.value = true
  const isStale = () =>
    disposed ||
    gen !== secondaryGen ||
    refreshAtStart !== refreshGen ||
    identity.epoch !== captureApiIdentity().epoch

  try {
    const data = await apiFetchCached<WebHomePayload>(SECONDARY_HOME_URL, {
      ttlMs: 15000,
      force,
      signal: controller.signal,
      onUpdate: (updated) => {
        if (isStale()) return
        applySecondaryFields(updated)
        secondaryError.value = ''
      },
      onError: (err) => {
        if (isStale() || isAbortError(err)) return
        secondaryError.value = isForbiddenError(err)
          ? '无权查看继续观看与统计'
          : `继续观看与统计刷新失败：${(err as any)?.message || '请稍后重试'}`
      },
    })
    if (isStale()) return
    applySecondaryFields(data)
    secondaryLoading.value = false
    secondaryError.value = ''
  } catch (e: any) {
    if (isAbortError(e) || isStale()) return
    if (isForbiddenError(e)) {
      resumeItems.value = []
      nextUpItems.value = []
      counts.value = null
      secondaryError.value = '无权查看继续观看与统计'
    } else if (!secondarySeeded) {
      secondaryError.value = e?.message || '网络请求失败，请检查服务器是否可访问。'
    } else {
      secondaryError.value = `继续观看与统计刷新失败：${e?.message || '请稍后重试'}`
    }
    secondaryLoading.value = false
  } finally {
    if (gen === secondaryGen) secondaryRetrying.value = false
  }
}

async function refreshHome() {
  if (disposed) return
  refreshGen += 1
  const gen = refreshGen
  const identity = captureApiIdentity()
  if (combinedMode) {
    await useCombinedHome(true, gen, identity)
    return
  }
  await Promise.all([loadPrimary(true), loadSecondary(true)])
}

async function retryLoad() {
  if (disposed) return
  if (combinedMode) {
    const gen = ++refreshGen
    await useCombinedHome(true, gen, captureApiIdentity())
    return
  }
  await Promise.all([loadPrimary(true), loadSecondary(true)])
}

async function retrySecondary() {
  await loadSecondary(true)
}


onMounted(() => {
  // Install listeners/timers synchronously before any await so unmount can always clean them.
  if (!prefersReducedMotion) {
    heroTimer = window.setInterval(() => {
      if (!heroPaused.value && featured.value.length > 1) stepHero(1)
    }, 7000)
  }

  const cachedPrimary = getCachedData<WebHomePayload>(PRIMARY_HOME_URL)
  const identity = captureApiIdentity()
  if (cachedPrimary) {
    hadCachedPrimary = true
    applyPrimaryFields(cachedPrimary, identity)
    primaryLoading.value = false
  }
  const cachedSecondary = getCachedData<WebHomePayload>(SECONDARY_HOME_URL)
  if (cachedSecondary) {
    hadCachedSecondary = true
    applySecondaryFields(cachedSecondary)
    secondaryLoading.value = false
  }

  void loadPrimary(false)
  void loadSecondary(false)

  unsubscribeInvalidation = onResourceInvalidated((detail) => {
    const prefixes = detail?.prefixes || []
    const affectsHome = prefixes.some(
      (p) => !p || p === '/api/web/home' || p.startsWith('/api/web/home?') || p.startsWith('/api/web/home-settings'),
    )
    if (!affectsHome) return
    void refreshHome()
  })
  window.addEventListener('emby-lite:home-settings-updated', refreshHome)
  window.addEventListener('emby-lite:resource-forbidden', onForbiddenResource)
})

function sectionsFromPath(path: string): string[] {
  try {
    const q = path.includes('?') ? path.slice(path.indexOf('?') + 1) : ''
    const params = new URLSearchParams(q)
    const raw = params.get('sections')
    return raw
      ? raw
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean)
      : []
  } catch {
    return []
  }
}

function onForbiddenResource(e: Event) {
  const detail = (e as CustomEvent<{ path?: string }>)?.detail
  const path = detail?.path || ''
  if (path && !path.startsWith('/api/web/home')) return
  const sections = sectionsFromPath(path)
  const affectsPrimary = sections.length === 0 || sections.some((s) => s === 'views' || s === 'latest' || s === 'featured')
  const affectsSecondary = sections.length === 0 || sections.some((s) => s === 'resume' || s === 'next_up' || s === 'counts')
  // Evict only the rejected section's own cache entry plus the unsectioned
  // full-package entry (which embeds every field and so may also carry the
  // now-rejected one) -- by EXACT path, never by prefix. A prefix eviction
  // of "/api/web/home" would also sweep up and abort the sibling section's
  // own, still-healthy cache entry and in-flight request.
  if (path) evictApiCacheExact(path)
  evictApiCacheExact('/api/web/home')
  if (affectsPrimary) {
    // Resource-level 403: stop fallback, clear every rejected private field
    // (not just views), and surface the authorization error while keeping identity.
    views.value = []
    latestItems.value = []
    featured.value = []
    viewsStore.reset()
    primaryError.value = '无权访问首页内容'
    primaryLoading.value = false
  }
  if (affectsSecondary) {
    resumeItems.value = []
    nextUpItems.value = []
    counts.value = null
    secondaryError.value = '无权查看继续观看与统计'
    secondaryLoading.value = false
  }
}

onBeforeUnmount(() => {
  disposed = true
  abortControllers()
  window.removeEventListener('emby-lite:home-settings-updated', refreshHome)
  window.removeEventListener('emby-lite:resource-forbidden', onForbiddenResource)
  unsubscribeInvalidation?.()
  unsubscribeInvalidation = null
  if (heroTimer) window.clearInterval(heroTimer)
})
</script>
