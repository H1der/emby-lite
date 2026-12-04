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
      v-else-if="loadError"
      kind="error"
      title="首页数据加载失败"
      :description="loadError"
      class="my-16"
    >
      <n-button type="primary" :loading="retrying" @click="retryLoad">重试</n-button>
    </StateBlock>

    <template v-else>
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
        <!-- Fallback is dark on purpose: the text over it is always white. -->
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
              <n-button size="large" ghost @click="router.push({ name: 'item', params: { id: currentHero.Id } })">
                详情信息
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
          <router-link v-if="auth.isAdmin" to="/admin?tab=libraries">
            <n-button size="small" quaternary type="primary">管理媒体库</n-button>
          </router-link>
        </SectionHeader>

        <StateBlock
          v-if="views.length === 0"
          title="暂无展示项"
          description="当前「我的媒体库」没有可展示的库，可在主屏幕设置中调整显示，或前往后台新建媒体库。"
        >
          <n-button secondary @click="showHomeSettings = true">主屏幕设置</n-button>
          <n-button v-if="auth.isAdmin" type="primary" @click="router.push('/admin?tab=libraries')">
            前往后台新建媒体库
          </n-button>
        </StateBlock>

        <div v-else class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5 3xl:grid-cols-6 4xl:grid-cols-8 gap-3 sm:gap-4">
          <LibraryCard v-for="lib in views" :key="lib.Id" :lib="lib" />
        </div>
      </section>

      <!-- Continue watching -->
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

    <HomeScreenSettingsModal v-model:show="showHomeSettings" @saved="refreshHome" />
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
import { apiFetchCached, getCachedData, itemImageUrl } from '../api/client'
import { useAuthStore } from '../stores/auth'
import PosterCard from '../components/PosterCard.vue'
import WideCard from '../components/WideCard.vue'
import LibraryCard from '../components/LibraryCard.vue'
import SectionHeader from '../components/SectionHeader.vue'
import StateBlock from '../components/StateBlock.vue'
import HomeScreenSettingsModal from '../components/HomeScreenSettingsModal.vue'

interface WebHomePayload {
  views: any[]
  resume: any[]
  next_up: any[]
  latest: any[]
  featured: any[]
  counts: { MovieCount?: number; SeriesCount?: number; EpisodeCount?: number }
}

const auth = useAuthStore()
const router = useRouter()

const views = ref<any[]>([])
const resumeItems = ref<any[]>([])
const nextUpItems = ref<any[]>([])
const latestItems = ref<any[]>([])
const featured = ref<any[]>([])
const counts = ref<WebHomePayload['counts'] | null>(null)
const initialLoading = ref(true)
const loadError = ref('')
const retrying = ref(false)
const showHomeSettings = ref(false)

const heroIndex = ref(0)
const heroPaused = ref(false)
let heroTimer: number | undefined
const resumeRailRef = ref<HTMLElement | null>(null)

const prefersReducedMotion = typeof window !== 'undefined' && window.matchMedia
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

function applyHomeData(data: WebHomePayload) {
  views.value = data?.views || []
  resumeItems.value = data?.resume || []
  nextUpItems.value = data?.next_up || []
  latestItems.value = data?.latest || []
  featured.value = data?.featured || []
  counts.value = data?.counts || null
  if (heroIndex.value >= featured.value.length) heroIndex.value = 0
}

async function refreshHome() {
  try {
    applyHomeData(await apiFetchCached<WebHomePayload>('/api/web/home', { force: true }))
  } catch {
    // silent: the visible data is still valid
  }
}

async function retryLoad() {
  retrying.value = true
  loadError.value = ''
  try {
    applyHomeData(await apiFetchCached<WebHomePayload>('/api/web/home', { force: true }))
  } catch (e: any) {
    loadError.value = e?.message || '网络请求失败，请检查服务器是否可访问。'
  } finally {
    retrying.value = false
    initialLoading.value = false
  }
}

onMounted(async () => {
  const cached = getCachedData<WebHomePayload>('/api/web/home')
  if (cached) {
    applyHomeData(cached)
    initialLoading.value = false
  }
  try {
    const fresh = await apiFetchCached<WebHomePayload>('/api/web/home', {
      ttlMs: 15000,
      onUpdate: (updated) => applyHomeData(updated),
    })
    applyHomeData(fresh)
  } catch (e: any) {
    if (!cached) loadError.value = e?.message || '网络请求失败，请检查服务器是否可访问。'
  } finally {
    initialLoading.value = false
  }

  window.addEventListener('emby-lite:home-settings-updated', refreshHome)
  if (!prefersReducedMotion) {
    heroTimer = window.setInterval(() => {
      if (!heroPaused.value && featured.value.length > 1) stepHero(1)
    }, 7000)
  }
})

onBeforeUnmount(() => {
  window.removeEventListener('emby-lite:home-settings-updated', refreshHome)
  if (heroTimer) window.clearInterval(heroTimer)
})
</script>
