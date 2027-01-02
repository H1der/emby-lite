<template>
  <div class="space-y-3">
    <!-- Top Control Header -->
    <div class="glass-panel rounded-xl px-3 sm:px-4 py-2.5 flex flex-wrap items-center justify-between gap-2">
      <div class="flex items-center gap-2.5 min-w-0">
        <n-button size="small" secondary @click="router.back()">← 返回</n-button>
        <h1 class="text-sm sm:text-base font-semibold text-ink truncate">
          <span>{{ displayTitle }}</span>
          <span v-if="episodeSubtitle" class="text-ink-muted font-normal ml-1.5">
            &gt; {{ episodeSubtitle }}
          </span>
        </h1>
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        <!-- Multi-Version pills (always shown for movies; episodes also have 版本 tab in sidebar) -->
        <template v-if="!isEpisodeMode && mediaSources.length > 1">
          <button
            v-for="(src, idx) in mediaSources"
            :key="src.Id"
            type="button"
            class="px-2.5 py-1 rounded-md text-xs font-semibold transition"
            :class="
              mediaSourceId === src.Id
                ? 'accent-gradient'
                : 'glass-pill text-ink-secondary hover:text-brand'
            "
            :style="mediaSourceId === src.Id ? 'color: #fff' : undefined"
            :aria-pressed="mediaSourceId === src.Id"
            :aria-label="'切换到版本 ' + sourceShortLabel(src, idx)"
            @click="switchSource(src)"
          >
            {{ sourceShortLabel(src, idx) }}
          </button>
        </template>

        <!-- Danmaku match status pill (shown only when danmaku is enabled in admin) -->
        <button
          v-if="danmakuEnabled"
          type="button"
          class="px-2.5 py-1 rounded-md text-xs font-medium transition glass-pill text-ink-secondary hover:text-brand hover:border-[var(--accent)]"
          :title="danmakuPillTooltip"
          @click="showDanmakuModal = true"
        >
          {{ danmakuPillLabel }}
        </button>

        <!-- External native players & direct link -->
        <template v-if="extPlay">
          <n-button size="small" secondary @click="copyUrl">复制直链</n-button>
          <n-button size="small" quaternary tag="a" :href="extPlay.players.iina">IINA</n-button>
          <n-button size="small" quaternary tag="a" :href="extPlay.players.potplayer">PotPlayer</n-button>
          <n-button size="small" quaternary tag="a" :href="extPlay.players.infuse">Infuse</n-button>
          <n-button v-if="extPlay.players.vlc" size="small" quaternary tag="a" :href="extPlay.players.vlc">VLC</n-button>
        </template>

        <!-- Desktop sidebar collapse toggle (episodes only) -->
        <n-button
          v-if="hasSidebar"
          size="small"
          secondary
          class="hidden lg:inline-flex"
          :title="sidebarCollapsed ? '展开选集面板' : '收起选集面板'"
          @click="sidebarCollapsed = !sidebarCollapsed"
        >
          {{ sidebarCollapsed ? '展开选集' : '收起选集' }}
        </n-button>
      </div>
    </div>

    <!-- Player + Collapsible Episode Sidebar -->
    <div
      class="grid gap-4 transition-all duration-200"
      :class="hasSidebar && !sidebarCollapsed ? 'grid-cols-1 lg:grid-cols-4' : 'grid-cols-1'"
    >
      <!-- Cinema Dark Theater Container -->
      <div
        class="rounded-xl overflow-hidden relative w-full"
        :class="
          hasSidebar && !sidebarCollapsed
            ? 'lg:col-span-3 aspect-video lg:aspect-auto lg:h-[min(calc(100svh-10.5rem),720px)] lg:min-h-[380px]'
            : 'aspect-video mx-auto max-h-[calc(100svh-12rem)] md:max-h-[calc(100svh-10.5rem)]'
        "
        style="background: #000"
      >
        <ArtVideoPlayer
          v-if="streamUrl"
          ref="playerRef"
          :url="streamUrl"
          :is-hls="isHlsStream"
          :poster="posterUrl"
          :theme-color="playerThemeColor"
          :resume-seconds="resumeSeconds"
          :subtitles="externalSubtitles"
          :versions="versionOptions"
          :active-version-id="mediaSourceId"
          :show-version-in-control="mediaSources.length > 1"
          :has-next-episode="!!nextEpisode"
          :has-prev-episode="!!prevEpisode"
          :intro-marker="introMarker"
          :is-admin="auth.isAdmin"
          :playback-error="playbackError"
          :loading-text="playerLoadingText"
          :danmaku-enabled="danmakuEnabled"
          :danmaku-comments="danmakuComments"
          :danmaku-status-text="danmakuStatusText"
          @play="report('start')"
          @pause="report('progress')"
          @ended="onPlaybackEnded"
          @timeupdate="onTimeUpdate"
          @error="onVideoError"
          @next-episode="playNextEpisode"
          @prev-episode="playPrevEpisode"
          @select-version="switchSource"
          @admin-set-intro="onAdminSetIntro"
          @admin-set-credits="onAdminSetCredits"
          @admin-clear-intro="onAdminClearIntro"
          @open-danmaku-search="showDanmakuModal = true"
        />
        <div
          v-else
          class="w-full h-full flex items-center justify-center text-sm"
          style="color: rgba(255, 255, 255, 0.65)"
        >
          正在准备播放流...
        </div>

        <!-- Skip Intro Floating Button -->
        <div v-if="showSkipIntro && !playbackError" class="absolute right-5 bottom-16 z-30">
          <button
            type="button"
            class="px-4 py-2 rounded-lg text-sm font-semibold transition shadow-lg"
            style="background: rgba(255, 255, 255, 0.92); color: #0f172a"
            @click="skipIntro"
          >
            跳过片头
          </button>
        </div>

        <!-- Credits / Next Episode Floating Action -->
        <div v-if="inCredits && !playbackError" class="absolute right-5 bottom-16 z-30">
          <button
            v-if="nextEpisode"
            type="button"
            class="px-4 py-2 rounded-lg text-sm font-semibold transition shadow-lg accent-gradient"
            style="color: #fff"
            @click="playNextEpisode"
          >
            播放下一集 →
          </button>
          <span
            v-else
            class="px-3 py-1.5 rounded-lg text-xs inline-block"
            style="background: rgba(0, 0, 0, 0.72); color: #fff"
          >
            片尾已开始
          </span>
        </div>

        <!-- Direct-play decode fallback notice -->
        <div
          v-if="playbackError"
          class="absolute inset-0 z-40 flex flex-col items-center justify-center p-6 text-center"
          style="background: rgba(0, 0, 0, 0.9)"
        >
          <p class="font-semibold text-base mb-2" style="color: #fbbf24">
            浏览器无法直接解码当前视频编码（本服务为纯直连 / 302 模式，不转码）
          </p>
          <p class="text-xs mb-5 max-w-md" style="color: rgba(255, 255, 255, 0.78)">
            建议使用上方外部原生播放器（IINA / PotPlayer / Infuse / VLC）或复制直链获得无损硬解播放体验。
          </p>
          <div class="flex flex-wrap items-center justify-center gap-2">
            <n-button v-if="extPlay" type="primary" @click="copyUrl">复制直连播放地址</n-button>
            <n-button size="medium" secondary @click="retryPlayback">重试播放</n-button>
          </div>
        </div>
      </div>

      <!-- Collapsible Episode / Version Sidebar -->
      <div
        v-if="hasSidebar && !sidebarCollapsed"
        class="h-[340px] lg:h-[min(calc(100svh-10.5rem),720px)] lg:min-h-[380px] lg:col-span-1"
      >
        <PlayEpisodeSidebar
          :seasons="seasons"
          :active-season-id="activeSeasonId"
          :episodes="episodes"
          :loading-episodes="loadingEpisodes"
          :current-item-id="currentItemId"
          :media-sources="mediaSources"
          :active-source-id="mediaSourceId"
          :source-label="sourceShortLabel"
          @select-season="onSelectSeason"
          @select-episode="playEpisode"
          @select-source="switchSource"
        />
      </div>
    </div>

    <!-- Danmaku Search & Binding Modal -->
    <DanmakuSearchModal
      v-if="danmakuEnabled"
      v-model:show="showDanmakuModal"
      :default-keyword="displayTitle"
      :is-episode="isEpisodeMode"
      :current-matched="danmakuMatched"
      :current-anime-title="danmakuAnimeTitle"
      :current-episode-id="danmakuEpisodeId"
      :current-episode-title="danmakuEpisodeTitle"
      :binding-scope="danmakuBindingScope"
      :comment-count="danmakuComments.length"
      :busy="danmakuLoading"
      @select="onSelectDanmakuBinding"
      @clear-binding="onClearDanmakuBinding"
      @refresh="onRefreshDanmaku"
      @plugin-disabled="onDanmakuPluginDisabled"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, useMessage } from 'naive-ui'
import {
  apiFetch,
  clearItemIntro,
  deleteDanmakuBinding,
  evictCachedData,
  getEnabledPlugins,
  getItemDanmaku,
  isPluginDisabledError,
  invalidateApiCache,
  itemImageUrl,
  saveDanmakuBinding,
  setItemIntroManual,
} from '../api/client'
import { useAuthStore } from '../stores/auth'
import { useThemeStore } from '../stores/theme'
import ArtVideoPlayer, {
  type DanmakuComment,
  type IntroMarkerInfo,
  type SubtitleTrack,
  type VersionOption,
} from '../components/ArtVideoPlayer.vue'
import DanmakuSearchModal from '../components/DanmakuSearchModal.vue'
import PlayEpisodeSidebar from '../components/PlayEpisodeSidebar.vue'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const themeStore = useThemeStore()
const message = useMessage()

const currentItemId = computed(() => String(route.params.id || ''))
const itemDetail = ref<any>(null)
const streamUrl = ref('')
const playSessionId = ref('')
const mediaSourceId = ref('')
const mediaSources = ref<any[]>([])
const resumeSeconds = ref(0)
const extPlay = ref<any>(null)
const playbackError = ref(false)
const playerLoadingText = ref('视频加载中...')
const playerRef = ref<InstanceType<typeof ArtVideoPlayer> | null>(null)

const introMarker = ref<IntroMarkerInfo | null>(null)
const showSkipIntro = ref(false)
const inCredits = ref(false)

// Danmaku state
const danmakuEnabled = ref(false)
const danmakuLoading = ref(false)
const danmakuMatched = ref(false)
const danmakuAnimeTitle = ref('')
const danmakuEpisodeId = ref(0)
const danmakuEpisodeTitle = ref('')
const danmakuBindingScope = ref('')
const danmakuComments = ref<DanmakuComment[]>([])
const showDanmakuModal = ref(false)
let danmakuGeneration = 0
// Fresh check per load/switch: the plugin can be toggled from admin at any time,
// so never cache a stale answer across episodes. Fail closed on errors.
async function isDanmakuPluginEnabled(): Promise<boolean> {
  try {
    const res = await getEnabledPlugins()
    const ids = Array.isArray(res?.enabled) ? res.enabled : []
    return ids.includes('danmaku')
  } catch {
    return false
  }
}

function clearDanmakuState() {
  danmakuMatched.value = false
  danmakuAnimeTitle.value = ''
  danmakuEpisodeId.value = 0
  danmakuEpisodeTitle.value = ''
  danmakuBindingScope.value = ''
  danmakuComments.value = []
}

function applyDanmakuPluginDisabled() {
  danmakuGeneration += 1
  danmakuEnabled.value = false
  danmakuLoading.value = false
  showDanmakuModal.value = false
  clearDanmakuState()
}


// Episode sidebar state
const seasons = ref<any[]>([])
const activeSeasonId = ref('')
const episodes = ref<any[]>([])
const loadingEpisodes = ref(false)
const sidebarCollapsed = ref(false)
let loadedSeriesId = ''

let progressTimer: number | undefined
let autoNextTimer: number | undefined
let activeItemIdForReport = ''
let loadGeneration = 0

const isEpisodeMode = computed(() => itemDetail.value?.Type === 'Episode')
const hasSidebar = computed(() => isEpisodeMode.value && (episodes.value.length > 0 || seasons.value.length > 0))

const playerThemeColor = computed(() => (themeStore.isDark ? '#38bdf8' : '#0284c7'))

const danmakuStatusText = computed(() => {
  if (danmakuLoading.value) return '加载中...'
  if (danmakuMatched.value) return `${danmakuComments.value.length} 条`
  return '未匹配'
})

const danmakuPillLabel = computed(() => `弹幕 · ${danmakuStatusText.value}`)

const danmakuPillTooltip = computed(() => {
  if (danmakuMatched.value) {
    const label = [danmakuAnimeTitle.value, danmakuEpisodeTitle.value].filter(Boolean).join(' · ')
    return label ? `${label}（点击切换弹幕）` : '点击搜索或切换弹幕'
  }
  return '点击手动搜索并匹配弹幕'
})

const displayTitle = computed(() => {
  const d = itemDetail.value
  if (!d) return '播放中'
  if (d.Type === 'Episode' && d.SeriesName) {
    return d.SeriesName
  }
  return d.Name || '播放中'
})

const episodeSubtitle = computed(() => {
  const d = itemDetail.value
  if (!d || d.Type !== 'Episode') return ''
  const s = typeof d.ParentIndexNumber === 'number' ? `S${String(d.ParentIndexNumber).padStart(2, '0')}` : ''
  const e = typeof d.IndexNumber === 'number' ? `E${String(d.IndexNumber).padStart(2, '0')}` : ''
  const code = `${s}${e}`
  const name = String(d.Name || '').trim()
  return [code, name].filter(Boolean).join(' · ')
})

const posterUrl = computed(() => {
  const d = itemDetail.value
  if (!d) return ''
  const backdrop = Array.isArray(d.BackdropImageTags) ? d.BackdropImageTags[0] : ''
  if (backdrop) return itemImageUrl(d.Id, 'Backdrop', backdrop, 1280)
  if (d.ImageTags?.Primary) return itemImageUrl(d.Id, 'Primary', d.ImageTags.Primary, 720)
  if (d.SeriesId && d.SeriesPrimaryImageTag) {
    return itemImageUrl(d.SeriesId, 'Primary', d.SeriesPrimaryImageTag, 720)
  }
  return ''
})

const activeMediaSource = computed<any>(() => {
  return mediaSources.value.find((s) => s.Id === mediaSourceId.value) || mediaSources.value[0] || null
})

function looksLikeM3u8(raw?: string): boolean {
  if (!raw) return false
  return /\.m3u8(?:$|[?#])/i.test(raw.trim())
}

const isHlsStream = computed(() => {
  const src = activeMediaSource.value
  if (src) {
    if (String(src.Container || '').toLowerCase() === 'm3u8') return true
    if (looksLikeM3u8(src.DirectStreamUrl) || looksLikeM3u8(src.Path)) return true
  }
  if (looksLikeM3u8(extPlay.value?.direct_url)) return true
  return looksLikeM3u8(streamUrl.value)
})

function normalizeSubtitleType(codec?: string): 'vtt' | 'srt' | 'ass' | null {
  const c = String(codec || '').toLowerCase().trim()
  if (c === 'vtt' || c === 'webvtt') return 'vtt'
  if (c === 'srt' || c === 'subrip') return 'srt'
  if (c === 'ass' || c === 'ssa') return 'ass'
  return null
}

function buildEmbyUrl(path: string): string {
  if (!path) return ''
  if (/^https?:\/\//i.test(path) || path.startsWith('/emby/')) return path
  return '/emby' + (path.startsWith('/') ? path : '/' + path)
}

const externalSubtitles = computed<SubtitleTrack[]>(() => {
  const src = activeMediaSource.value
  const streams = Array.isArray(src?.MediaStreams) ? src.MediaStreams : []
  const out: SubtitleTrack[] = []
  for (const st of streams) {
    if (!st || String(st.Type || '').toLowerCase() !== 'subtitle') continue
    if (!st.IsExternal || !st.DeliveryUrl) continue
    const subType = normalizeSubtitleType(st.Codec)
    if (!subType) continue
    out.push({
      id: `${src.Id}-${st.Index}`,
      label: String(st.DisplayTitle || st.Title || st.Language || `字幕 ${out.length + 1}`),
      url: buildEmbyUrl(String(st.DeliveryUrl)),
      type: subType,
      isDefault: Boolean(st.IsDefault),
    })
  }
  return out
})

const versionOptions = computed<VersionOption[]>(() =>
  mediaSources.value.map((src, idx) => ({
    id: String(src.Id),
    label: sourceShortLabel(src, idx),
    source: src,
  })),
)

const currentEpisodeIdx = computed(() => episodes.value.findIndex((e) => e.Id === currentItemId.value))
const prevEpisode = computed(() => (currentEpisodeIdx.value > 0 ? episodes.value[currentEpisodeIdx.value - 1] : null))
const nextEpisode = computed(() =>
  currentEpisodeIdx.value >= 0 && currentEpisodeIdx.value < episodes.value.length - 1
    ? episodes.value[currentEpisodeIdx.value + 1]
    : null,
)

function sourceShortLabel(src: any, idx: number): string {
  const full = String(src?.Name || '').trim()
  const baseName = String(itemDetail.value?.Name || '')
  const prefix = baseName + ' - '
  if (baseName && full.startsWith(prefix) && full.length > prefix.length) {
    return full.slice(prefix.length)
  }
  const parts: string[] = []
  const w = Number(src?.Width || 0)
  const h = Number(src?.Height || 0)
  if (w >= 3800 || h >= 2100) parts.push('4K')
  else if (w >= 1900 || h >= 1000) parts.push('1080P')
  else if (w >= 1200 || h >= 700) parts.push('720P')
  if (src?.HDRType && src.HDRType !== 'SDR') parts.push(String(src.HDRType).toUpperCase())
  if (src?.VideoCodec) parts.push(String(src.VideoCodec).toUpperCase())
  return parts.length > 0 ? parts.join(' ') : `版本 ${idx + 1}`
}

async function report(kind: 'start' | 'progress' | 'stop', explicitItemId?: string) {
  const targetId = explicitItemId || activeItemIdForReport || currentItemId.value
  if (!targetId) return
  const uid = auth.user?.Id || ''
  const idGen = auth.identityGen
  const st = playerRef.value?.getPlaybackState()
  const posTicks = st ? Math.floor(st.currentTime * 1e7) : 0
  const durTicks = st && st.duration > 0 ? Math.floor(st.duration * 1e7) : 0
  const path =
    kind === 'start'
      ? '/emby/Sessions/Playing'
      : kind === 'stop'
        ? '/emby/Sessions/Playing/Stopped'
        : '/emby/Sessions/Playing/Progress'
  let reported = false
  try {
    await apiFetch(path, {
      method: 'POST',
      body: JSON.stringify({
        ItemId: targetId,
        MediaSourceId: mediaSourceId.value,
        PlaySessionId: playSessionId.value,
        PositionTicks: posTicks,
        RunTimeTicks: durTicks > 0 ? durTicks : undefined,
        IsPaused: st ? st.paused : false,
      }),
    })
    reported = true
  } catch {
    // ignore playback report errors
  }
  if (!reported || auth.user?.Id !== uid || auth.identityGen !== idGen) return
  if (kind === 'stop') {
    invalidateApiCache('/api/web/home')
    if (uid) invalidateApiCache(`/emby/Users/${uid}/Items`)
  } else if (kind === 'progress' && posTicks > 0) {
    // Evict stored first-page cache entries without aborting an active
    // foreground LibraryView load if the user navigated back while this
    // heartbeat was in flight.
    if (uid) evictCachedData(`/emby/Users/${uid}/Items`)
    if (durTicks > 0 && posTicks / durTicks >= 0.85) {
      evictCachedData('/api/web/home')
    }
  }
}

function onTimeUpdate(payload: { currentTime: number; duration: number }) {
  const m = introMarker.value
  if (!m || !m.has_marker) {
    showSkipIntro.value = false
    inCredits.value = false
    return
  }
  const t = payload.currentTime
  showSkipIntro.value = m.intro_end_secs > m.intro_start_secs && t >= m.intro_start_secs && t < m.intro_end_secs
  inCredits.value = m.credits_start_secs > 0 && t >= m.credits_start_secs
}

function skipIntro() {
  if (introMarker.value?.intro_end_secs) {
    playerRef.value?.seekTo(introMarker.value.intro_end_secs)
    showSkipIntro.value = false
  }
}

function onPlaybackEnded() {
  report('stop')
  if (nextEpisode.value) {
    playerRef.value?.showNotice('即将自动播放下一集...')
    clearAutoNextTimer()
    autoNextTimer = window.setTimeout(() => {
      playNextEpisode()
    }, 1500)
  }
}

function clearAutoNextTimer() {
  if (autoNextTimer) {
    window.clearTimeout(autoNextTimer)
    autoNextTimer = undefined
  }
}

function onVideoError() {
  playbackError.value = true
}

function retryPlayback() {
  const current = streamUrl.value
  if (!current) return
  playbackError.value = false
  streamUrl.value = ''
  window.setTimeout(() => {
    streamUrl.value = current
  }, 50)
}

async function copyUrl() {
  if (!extPlay.value?.direct_url) return
  await navigator.clipboard.writeText(extPlay.value.direct_url)
  message.success('已复制直连地址')
}

async function switchSource(src: any) {
  if (!src || src.Id === mediaSourceId.value) return
  clearAutoNextTimer()
  const st = playerRef.value?.getPlaybackState()
  if (st && st.currentTime > 0) {
    resumeSeconds.value = st.currentTime
  }
  playbackError.value = false
  playerLoadingText.value = '正在切换版本...'
  mediaSourceId.value = src.Id
  const ext = await apiFetch(
    `/api/web/external-play/${currentItemId.value}?media_source_id=${encodeURIComponent(src.Id)}`,
  ).catch(() => extPlay.value)
  extPlay.value = ext
  streamUrl.value = buildEmbyUrl(src.DirectStreamUrl)
}

async function loadSeriesContext(seriesId: string, preferredSeasonId: string) {
  if (!seriesId) return
  loadingEpisodes.value = true
  try {
    if (loadedSeriesId !== seriesId) {
      const sRes = await apiFetch(`/emby/Shows/${encodeURIComponent(seriesId)}/Seasons`).catch(() => ({ Items: [] }))
      seasons.value = sRes?.Items || []
      loadedSeriesId = seriesId
    }
    const targetSeasonId =
      preferredSeasonId ||
      (activeSeasonId.value && seasons.value.some((s) => s.Id === activeSeasonId.value)
        ? activeSeasonId.value
        : seasons.value[0]?.Id || '')
    if (targetSeasonId && (targetSeasonId !== activeSeasonId.value || episodes.value.length === 0)) {
      activeSeasonId.value = targetSeasonId
      const eRes = await apiFetch(
        `/emby/Shows/${encodeURIComponent(seriesId)}/Episodes?SeasonId=${encodeURIComponent(targetSeasonId)}`,
      ).catch(() => ({ Items: [] }))
      episodes.value = eRes?.Items || []
    }
  } finally {
    loadingEpisodes.value = false
  }
}

async function onSelectSeason(seasonId: string) {
  const seriesId = itemDetail.value?.SeriesId
  if (!seriesId || !seasonId || seasonId === activeSeasonId.value) return
  activeSeasonId.value = seasonId
  loadingEpisodes.value = true
  try {
    const eRes = await apiFetch(
      `/emby/Shows/${encodeURIComponent(seriesId)}/Episodes?SeasonId=${encodeURIComponent(seasonId)}`,
    ).catch(() => ({ Items: [] }))
    episodes.value = eRes?.Items || []
  } finally {
    loadingEpisodes.value = false
  }
}

function playEpisode(ep: any) {
  if (!ep?.Id || ep.Id === currentItemId.value) return
  clearAutoNextTimer()
  router.replace({ name: 'play', params: { id: ep.Id } })
}

function playNextEpisode() {
  if (nextEpisode.value) {
    playEpisode(nextEpisode.value)
  }
}

function playPrevEpisode() {
  if (prevEpisode.value) {
    playEpisode(prevEpisode.value)
  }
}

async function onAdminSetIntro(secs: number) {
  const id = currentItemId.value
  if (!id || !auth.isAdmin) return
  try {
    const cur = introMarker.value
    await setItemIntroManual(id, {
      intro_start_secs: cur?.intro_start_secs || 0,
      intro_end_secs: secs,
      credits_start_secs: cur?.credits_start_secs || 0,
      apply_season: false,
    })
    introMarker.value = await apiFetch(`/api/web/intro/${id}`).catch(() => introMarker.value)
    message.success('片头结束时间已保存')
  } catch (e: any) {
    message.error(e?.message || '保存片头时间失败')
  }
}

async function onAdminSetCredits(secs: number) {
  const id = currentItemId.value
  if (!id || !auth.isAdmin) return
  try {
    const cur = introMarker.value
    await setItemIntroManual(id, {
      intro_start_secs: cur?.intro_start_secs || 0,
      intro_end_secs: cur?.intro_end_secs || 0,
      credits_start_secs: secs,
      apply_season: false,
    })
    introMarker.value = await apiFetch(`/api/web/intro/${id}`).catch(() => introMarker.value)
    message.success('片尾开始时间已保存')
  } catch (e: any) {
    message.error(e?.message || '保存片尾时间失败')
  }
}

async function onAdminClearIntro() {
  const id = currentItemId.value
  if (!id || !auth.isAdmin) return
  try {
    await clearItemIntro(id, false)
    introMarker.value = null
    showSkipIntro.value = false
    inCredits.value = false
    message.success('片头片尾标记已清除')
  } catch (e: any) {
    message.error(e?.message || '清除标记失败')
  }
}

async function fetchItemDanmaku(id: string, opts?: { refresh?: boolean }) {
  if (!id) return
  const gen = ++danmakuGeneration
  const isStale = () => gen !== danmakuGeneration || currentItemId.value !== id
  const pluginOn = await isDanmakuPluginEnabled()
  if (isStale()) return
  if (!pluginOn) {
    applyDanmakuPluginDisabled()
    return
  }
  danmakuLoading.value = true
  try {
    const res = await getItemDanmaku(id, { refresh: opts?.refresh })
    if (isStale()) return
    danmakuEnabled.value = Boolean(res?.enabled)
    danmakuMatched.value = Boolean(res?.matched)
    danmakuAnimeTitle.value = String(res?.anime_title || '')
    danmakuEpisodeId.value = Number(res?.episode_id || 0)
    danmakuEpisodeTitle.value = String(res?.episode_title || '')
    danmakuBindingScope.value = String(res?.binding_scope || '')
    danmakuComments.value = Array.isArray(res?.comments) ? res.comments : []
  } catch (e: any) {
    if (isStale()) return
    if (isPluginDisabledError(e)) {
      // Plugin was disabled mid-session: degrade quietly and hide all danmaku UI.
      applyDanmakuPluginDisabled()
      return
    }
    danmakuMatched.value = false
    danmakuComments.value = []
  } finally {
    if (!isStale()) {
      danmakuLoading.value = false
    }
  }
}

async function onSelectDanmakuBinding(payload: {
  scope: 'item' | 'season'
  anime_id: number
  anime_title: string
  episode_id: number
  episode_title: string
}) {
  const id = currentItemId.value
  if (!id) return
  const gen = danmakuGeneration
  danmakuLoading.value = true
  try {
    await saveDanmakuBinding(id, payload)
    if (gen !== danmakuGeneration || currentItemId.value !== id) return
    showDanmakuModal.value = false
    await fetchItemDanmaku(id)
    if (currentItemId.value === id && danmakuGeneration === gen + 1) {
      message.success(
        payload.scope === 'season' ? '已绑定本季弹幕并加载完成' : '已切换弹幕并记住当前条目绑定',
      )
    }
  } catch (e: any) {
    if (gen !== danmakuGeneration || currentItemId.value !== id) return
    danmakuLoading.value = false
    if (isPluginDisabledError(e)) {
      applyDanmakuPluginDisabled()
      return
    }
    message.error(e?.message || '保存弹幕绑定失败')
  }
}

async function onClearDanmakuBinding() {
  const id = currentItemId.value
  if (!id) return
  const gen = danmakuGeneration
  danmakuLoading.value = true
  try {
    await deleteDanmakuBinding(id, true)
    if (gen !== danmakuGeneration || currentItemId.value !== id) return
    await fetchItemDanmaku(id)
    if (currentItemId.value === id && danmakuGeneration === gen + 1) {
      message.success('已清除自定义绑定并重新自动匹配')
    }
  } catch (e: any) {
    if (gen !== danmakuGeneration || currentItemId.value !== id) return
    danmakuLoading.value = false
    if (isPluginDisabledError(e)) {
      applyDanmakuPluginDisabled()
      return
    }
    message.error(e?.message || '清除绑定失败')
  }
}

async function onRefreshDanmaku() {
  const id = currentItemId.value
  if (!id) return
  await fetchItemDanmaku(id, { refresh: true })
  if (danmakuMatched.value) {
    message.success(`已重新拉取 ${danmakuComments.value.length} 条弹幕`)
  }
}
function onDanmakuPluginDisabled() {
  applyDanmakuPluginDisabled()
}

async function loadItem(id: string) {
  const uid = auth.user?.Id
  if (!uid || !id) return

  clearAutoNextTimer()
  const gen = ++loadGeneration
  // Invalidate any in-flight danmaku and player loads for the previous item immediately.
  danmakuGeneration += 1
  danmakuEnabled.value = false
  danmakuLoading.value = false
  showDanmakuModal.value = false
  clearDanmakuState()

  if (activeItemIdForReport && activeItemIdForReport !== id) {
    await report('stop', activeItemIdForReport)
    if (gen !== loadGeneration || currentItemId.value !== id) return
  }
  if (gen !== loadGeneration || currentItemId.value !== id) return

  playbackError.value = false
  showSkipIntro.value = false
  inCredits.value = false
  playerLoadingText.value = '视频加载中...'
  streamUrl.value = ''
  const querySourceId = typeof route.query.source === 'string' ? route.query.source : ''
  const [detail, pb, ext, intro] = await Promise.all([
    apiFetch(`/emby/Users/${uid}/Items/${id}`),
    apiFetch(`/emby/Items/${id}/PlaybackInfo`, { method: 'POST', body: '{}' }),
    apiFetch(
      `/api/web/external-play/${id}${querySourceId ? `?media_source_id=${encodeURIComponent(querySourceId)}` : ''}`,
    ).catch(() => null),
    apiFetch(`/api/web/intro/${id}`).catch(() => null),
  ])

  if (gen !== loadGeneration) return

  activeItemIdForReport = id
  itemDetail.value = detail
  resumeSeconds.value = (detail?.UserData?.PlaybackPositionTicks || 0) / 1e7
  playSessionId.value = pb?.PlaySessionId || ''
  mediaSources.value = pb?.MediaSources || []
  extPlay.value = ext
  introMarker.value = intro

  const src = (querySourceId && mediaSources.value.find((s) => s.Id === querySourceId)) || mediaSources.value[0]
  if (src) {
    mediaSourceId.value = src.Id
    streamUrl.value = buildEmbyUrl(src.DirectStreamUrl)
  } else {
    mediaSourceId.value = ''
    streamUrl.value = ''
  }

  if (detail?.Type === 'Episode' && detail?.SeriesId) {
    loadSeriesContext(String(detail.SeriesId), String(detail.SeasonId || ''))
  } else {
    loadedSeriesId = ''
    seasons.value = []
    episodes.value = []
    activeSeasonId.value = ''
  }

  // Load danmaku asynchronously without blocking video playback startup.
  fetchItemDanmaku(id)
}

function handleVisibilitySave() {
  if (document.visibilityState === 'hidden') {
    const st = playerRef.value?.getPlaybackState()
    if (st && st.currentTime > 1) {
      report('progress')
    }
  }
}

function handleBeforeUnload() {
  report('stop')
}

watch(
  currentItemId,
  (nextId) => {
    if (nextId) {
      loadItem(nextId)
    }
  },
  { immediate: true },
)

onMounted(() => {
  progressTimer = window.setInterval(() => {
    const st = playerRef.value?.getPlaybackState()
    if (st && !st.paused) {
      report('progress')
    }
  }, 10000)
  document.addEventListener('visibilitychange', handleVisibilitySave)
  window.addEventListener('beforeunload', handleBeforeUnload)
})

onBeforeUnmount(() => {
  loadGeneration += 1
  danmakuGeneration += 1
  showDanmakuModal.value = false
  danmakuLoading.value = false
  clearDanmakuState()
  clearAutoNextTimer()
  if (progressTimer) window.clearInterval(progressTimer)
  document.removeEventListener('visibilitychange', handleVisibilitySave)
  window.removeEventListener('beforeunload', handleBeforeUnload)
  report('stop')
})
</script>
