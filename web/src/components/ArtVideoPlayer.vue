<template>
  <div class="relative w-full h-full">
    <div
      ref="containerRef"
      class="art-host w-full h-full overflow-hidden rounded-xl"
      :class="{ 'is-init-loading': videoLoading && !playbackError }"
      style="background: #000"
    />

    <!-- Loading Overlay (aligned with LunaTV player loading mask) -->
    <div
      v-if="videoLoading && !playbackError"
      class="absolute inset-0 flex flex-col items-center justify-center rounded-xl z-[70] pointer-events-none transition-opacity duration-200"
      style="background: rgba(0, 0, 0, 0.72)"
    >
      <div
        class="w-10 h-10 rounded-full border-2 animate-spin mb-3"
        style="border-color: rgba(255, 255, 255, 0.2); border-top-color: var(--accent)"
        aria-hidden="true"
      />
      <p class="text-sm font-medium" style="color: rgba(255, 255, 255, 0.9)">
        {{ loadingText }}
      </p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Artplayer, { type Setting } from 'artplayer'
import artplayerPluginDanmuku, { type Danmu, type Mode, type Option as DanmukuOption, type Result as DanmukuResult } from 'artplayer-plugin-danmuku'
import Hls from 'hls.js'

export interface DanmakuComment {
  text: string
  time: number
  mode: Mode
  color: string
}

export interface SubtitleTrack {
  id: string
  label: string
  url: string
  type: 'vtt' | 'srt' | 'ass'
  isDefault: boolean
}

export interface VersionOption {
  id: string
  label: string
  source: any
}

export interface IntroMarkerInfo {
  has_marker: boolean
  intro_start_secs: number
  intro_end_secs: number
  credits_start_secs: number
}

interface WakeLockSentinelLike {
  released?: boolean
  release: () => Promise<void>
}

interface VideoWithHls extends HTMLVideoElement {
  hls?: Hls
}

const VOLUME_STORAGE_KEY = 'emby_lite_player_volume'
const RATE_STORAGE_KEY = 'emby_lite_player_rate'
const AUTO_SKIP_STORAGE_KEY = 'emby_lite_auto_skip_intro'
const DANMAKU_PREFS_STORAGE_KEY = 'emby_lite_danmaku_prefs'
const PLAYBACK_RATES = [0.5, 0.75, 1, 1.25, 1.5, 2, 3] as const
const PLAYBACK_RATES_DESC = [...PLAYBACK_RATES].reverse()

interface DanmakuPrefs {
  visible: boolean
  opacity: number
  fontSize: number | `${number}%`
  speed: number
  margin: [number | `${number}%`, number | `${number}%`]
  antiOverlap: boolean
  synchronousPlayback: boolean
  modes: Mode[]
}

const DEFAULT_DANMAKU_PREFS: DanmakuPrefs = {
  visible: true,
  opacity: 0.85,
  fontSize: 22,
  speed: 6,
  margin: [10, '25%'],
  antiOverlap: true,
  synchronousPlayback: true,
  modes: [0, 1, 2],
}

const DANMAKU_ICON_SVG =
  '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/><path d="M8 9h8"/><path d="M8 13h5"/></svg>'

const OFFSET_ICON_SVG =
  '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg>'

const LOADING_ICON_SVG =
  '<svg xmlns="http://www.w3.org/2000/svg" width="44" height="44" viewBox="0 0 50 50"><path d="M25.251 6.461c-10.318 0-18.683 8.365-18.683 18.683h4.068c0-8.07 6.545-14.615 14.615-14.615V6.461z" fill="var(--art-theme, #38bdf8)"><animateTransform attributeName="transform" attributeType="XML" dur="0.9s" from="0 25 25" repeatCount="indefinite" to="360 25 25" type="rotate"/></path></svg>'

const NEXT_ICON_SVG =
  '<i class="art-icon flex items-center justify-center"><svg width="22" height="22" viewBox="0 0 22 22" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z" fill="currentColor"/></svg></i>'

const INTRO_ICON_SVG =
  '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><circle cx="5" cy="12" r="2" fill="currentColor"/><path d="M9 12L17 12" stroke="currentColor" stroke-width="2"/><path d="M17 6L17 18" stroke="currentColor" stroke-width="2"/></svg>'

const CREDITS_ICON_SVG =
  '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M7 6L7 18" stroke="currentColor" stroke-width="2"/><path d="M7 12L15 12" stroke="currentColor" stroke-width="2"/><circle cx="19" cy="12" r="2" fill="currentColor"/></svg>'

const SUBTITLE_ICON_SVG =
  '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="4" width="20" height="16" rx="2"/><path d="M7 15h4"/><path d="M15 15h2"/><path d="M7 11h2"/><path d="M13 11h4"/></svg>'

const props = defineProps<{
  url: string
  isHls: boolean
  poster?: string
  themeColor: string
  resumeSeconds?: number
  subtitles?: SubtitleTrack[]
  versions?: VersionOption[]
  activeVersionId?: string
  showVersionInControl?: boolean
  hasNextEpisode?: boolean
  hasPrevEpisode?: boolean
  introMarker?: IntroMarkerInfo | null
  isAdmin?: boolean
  playbackError?: boolean
  loadingText?: string
  danmakuEnabled?: boolean
  danmakuComments?: DanmakuComment[]
  danmakuStatusText?: string
}>()

const emit = defineEmits<{
  (e: 'play'): void
  (e: 'pause'): void
  (e: 'ended'): void
  (e: 'timeupdate', payload: { currentTime: number; duration: number }): void
  (e: 'error'): void
  (e: 'next-episode'): void
  (e: 'prev-episode'): void
  (e: 'select-version', source: any): void
  (e: 'admin-set-intro', seconds: number): void
  (e: 'admin-set-credits', seconds: number): void
  (e: 'admin-clear-intro'): void
  (e: 'open-danmaku-search'): void
}>()

const containerRef = ref<HTMLDivElement | null>(null)
const videoLoading = ref(true)

let art: Artplayer | null = null
let wakeLock: WakeLockSentinelLike | null = null
let pendingResume: number | null = null
let lastSkipCheckAt = 0
let autoSkippedIntro = false
let autoSkippedCredits = false

function readStoredNumber(key: string, fallback: number, min: number, max: number): number {
  try {
    const raw = localStorage.getItem(key)
    if (raw !== null) {
      const n = Number(raw)
      if (Number.isFinite(n) && n >= min && n <= max) return n
    }
  } catch {}
  return fallback
}

function readAutoSkip(): boolean {
  try {
    return localStorage.getItem(AUTO_SKIP_STORAGE_KEY) === 'true'
  } catch {
    return false
  }
}

const lastVolume = ref(readStoredNumber(VOLUME_STORAGE_KEY, 0.7, 0, 1))
const lastPlaybackRate = ref(readStoredNumber(RATE_STORAGE_KEY, 1, 0.5, 3))
const autoSkipEnabled = ref(readAutoSkip())
const danmakuOffsetSecs = ref(0)
let danmakuPluginAttached = false
let danmakuLoadChain: Promise<void> = Promise.resolve()
let danmakuLoadSeq = 0
let suppressDanmakuPrefPersist = false

function readDanmakuPrefs(): DanmakuPrefs {
  try {
    const raw = localStorage.getItem(DANMAKU_PREFS_STORAGE_KEY)
    if (raw) {
      const parsed = JSON.parse(raw)
      return {
        visible: typeof parsed.visible === 'boolean' ? parsed.visible : DEFAULT_DANMAKU_PREFS.visible,
        opacity:
          typeof parsed.opacity === 'number' && parsed.opacity >= 0.1 && parsed.opacity <= 1
            ? parsed.opacity
            : DEFAULT_DANMAKU_PREFS.opacity,
        fontSize:
          typeof parsed.fontSize === 'number' || typeof parsed.fontSize === 'string'
            ? parsed.fontSize
            : DEFAULT_DANMAKU_PREFS.fontSize,
        speed:
          typeof parsed.speed === 'number' && parsed.speed >= 1 && parsed.speed <= 10
            ? parsed.speed
            : DEFAULT_DANMAKU_PREFS.speed,
        margin:
          Array.isArray(parsed.margin) && parsed.margin.length === 2
            ? [parsed.margin[0], parsed.margin[1]]
            : DEFAULT_DANMAKU_PREFS.margin,
        antiOverlap:
          typeof parsed.antiOverlap === 'boolean' ? parsed.antiOverlap : DEFAULT_DANMAKU_PREFS.antiOverlap,
        synchronousPlayback:
          typeof parsed.synchronousPlayback === 'boolean'
            ? parsed.synchronousPlayback
            : DEFAULT_DANMAKU_PREFS.synchronousPlayback,
        modes:
          Array.isArray(parsed.modes) && parsed.modes.every((m: any) => m === 0 || m === 1 || m === 2)
            ? parsed.modes
            : DEFAULT_DANMAKU_PREFS.modes,
      }
    }
  } catch {}
  return { ...DEFAULT_DANMAKU_PREFS }
}

function saveDanmakuPrefs(patch: Partial<DanmakuPrefs>) {
  try {
    const merged = { ...readDanmakuPrefs(), ...patch }
    localStorage.setItem(DANMAKU_PREFS_STORAGE_KEY, JSON.stringify(merged))
  } catch {}
}

function buildShiftedDanmuku(comments: DanmakuComment[] | undefined, offsetSecs: number): Danmu[] {
  if (!comments || comments.length === 0) return []
  return comments.map((c) => ({
    text: c.text,
    time: Math.max(0, Number(c.time || 0) + offsetSecs),
    mode: c.mode ?? 0,
    color: c.color || '#ffffff',
  }))
}

function formatOffsetLabel(secs: number): string {
  if (Math.abs(secs) < 0.01) return '0s'
  const sign = secs > 0 ? '+' : ''
  return `${sign}${Number(secs.toFixed(1))}s`
}

function formatRateLabel(rate: number): string {
  return Math.abs(rate - 1) < 0.01 ? '倍速' : `${rate}x`
}

function syncPlaybackRateControl(instance: Artplayer | null, rate: number) {
  if (!instance) return
  const ctrl = instance.controls['emby-playback-rate']
  if (!ctrl) return
  const valEl = ctrl.querySelector('.art-selector-value')
  if (valEl) {
    valEl.textContent = formatRateLabel(rate)
  }
  const items = ctrl.querySelectorAll('.art-selector-item')
  items.forEach((el, idx) => {
    const r = PLAYBACK_RATES_DESC[idx]
    if (typeof r === 'number' && Math.abs(r - rate) < 0.01) {
      el.classList.add('art-current')
    } else {
      el.classList.remove('art-current')
    }
  })
}

function buildDanmakuOption(): DanmukuOption {
  const prefs = readDanmakuPrefs()
  return {
    danmuku: [],
    emitter: false,
    visible: prefs.visible,
    opacity: prefs.opacity,
    fontSize: prefs.fontSize,
    speed: prefs.speed,
    margin: prefs.margin,
    antiOverlap: prefs.antiOverlap,
    synchronousPlayback: prefs.synchronousPlayback,
    modes: prefs.modes,
  }
}

function getDanmakuPlugin(instance: Artplayer | null): DanmukuResult | null {
  if (!instance) return null
  return (instance.plugins.artplayerPluginDanmuku as DanmukuResult | undefined) || null
}

function buildDanmakuSettings(): Setting[] {
  return [
    {
      name: 'emby-danmaku-search',
      html: '搜索 / 切换弹幕',
      icon: DANMAKU_ICON_SVG,
      tooltip: props.danmakuStatusText || '点击匹配',
      onClick() {
        if (art) {
          if (art.fullscreen) art.fullscreen = false
          if (art.fullscreenWeb) art.fullscreenWeb = false
        }
        emit('open-danmaku-search')
        return props.danmakuStatusText || '点击匹配'
      },
    },
    {
      name: 'emby-danmaku-offset',
      html: '弹幕时间偏移',
      icon: OFFSET_ICON_SVG,
      tooltip: formatOffsetLabel(danmakuOffsetSecs.value),
      range: [danmakuOffsetSecs.value, -30, 30, 0.5],
      onChange(item) {
        const val = Number(item.range?.[0] ?? 0)
        return formatOffsetLabel(val)
      },
      onRange(item) {
        const val = Number(item.range?.[0] ?? 0)
        danmakuOffsetSecs.value = val
        reloadDanmakuData()
        if (art) {
          art.notice.show = `弹幕时间偏移：${formatOffsetLabel(val)}`
        }
        return formatOffsetLabel(val)
      },
    },
  ]
}

function bindDanmakuPersistence(instance: Artplayer) {
  instance.on('artplayerPluginDanmuku:hide', () => {
    if (suppressDanmakuPrefPersist) return
    saveDanmakuPrefs({ visible: false })
  })
  instance.on('artplayerPluginDanmuku:show', () => {
    if (suppressDanmakuPrefPersist) return
    saveDanmakuPrefs({ visible: true })
  })
  instance.on('artplayerPluginDanmuku:config', (opt: any) => {
    if (!opt) return
    const patch: Partial<DanmakuPrefs> = {}
    if (typeof opt.opacity === 'number') patch.opacity = opt.opacity
    if (typeof opt.fontSize === 'number' || typeof opt.fontSize === 'string') patch.fontSize = opt.fontSize
    if (typeof opt.speed === 'number') patch.speed = opt.speed
    if (Array.isArray(opt.margin) && opt.margin.length === 2) patch.margin = [opt.margin[0], opt.margin[1]]
    if (typeof opt.antiOverlap === 'boolean') patch.antiOverlap = opt.antiOverlap
    if (typeof opt.synchronousPlayback === 'boolean') patch.synchronousPlayback = opt.synchronousPlayback
    if (Array.isArray(opt.modes)) patch.modes = opt.modes
    saveDanmakuPrefs(patch)
  })
}

async function ensureDanmakuPlugin(): Promise<boolean> {
  if (!art || !props.danmakuEnabled) return false
  if (!danmakuPluginAttached && !getDanmakuPlugin(art)) {
    danmakuPluginAttached = true
    try {
      await art.plugins.add(artplayerPluginDanmuku(buildDanmakuOption()))
      bindDanmakuPersistence(art)
      for (const s of buildDanmakuSettings()) {
        if (!art.setting.find(String(s.name))) {
          art.setting.add(s)
        }
      }
      return true
    } catch {
      danmakuPluginAttached = false
    }
  }
  return false
}

function removeDanmakuControlEntries(instance: Artplayer | null) {
  if (!instance) return
  try {
    if (instance.setting.find('emby-danmaku-search')) instance.setting.remove('emby-danmaku-search')
    if (instance.setting.find('emby-danmaku-offset')) instance.setting.remove('emby-danmaku-offset')
  } catch {}
}

function clearDanmakuData() {
  // Bump the sequence so any queued/awaited load cannot backfill after we clear.
  danmakuLoadSeq += 1
  const seq = danmakuLoadSeq
  const currentArt = art
  // Remove danmaku entry points immediately while disabled.
  removeDanmakuControlEntries(currentArt)
  // Serialize clearing onto the existing chain so an in-flight load finishes first and cannot refill.
  danmakuLoadChain = danmakuLoadChain
    .catch(() => {})
    .then(async () => {
      if (art !== currentArt || seq !== danmakuLoadSeq) return
      const activePlugin = getDanmakuPlugin(currentArt)
      if (!activePlugin) return
      suppressDanmakuPrefPersist = true
      try {
        activePlugin.config({ ...activePlugin.option, danmuku: [] })
      } catch {
      } finally {
        suppressDanmakuPrefPersist = false
      }
      if (art !== currentArt || seq !== danmakuLoadSeq) return
      // Call load() with no arguments so the plugin resets its internal queue and DOM.
      try {
        await (activePlugin as any).load?.()
      } catch {}
      if (art !== currentArt || seq !== danmakuLoadSeq) return
      suppressDanmakuPrefPersist = true
      try {
        ;(activePlugin as any).hide?.()
      } catch {
      } finally {
        suppressDanmakuPrefPersist = false
      }
    })
    .catch(() => {})
}

function reloadDanmakuData() {
  const currentArt = art
  const plugin = getDanmakuPlugin(currentArt)
  if (!plugin) return
  if (!props.danmakuEnabled) {
    clearDanmakuData()
    return
  }
  const seq = ++danmakuLoadSeq
  const shifted = buildShiftedDanmuku(props.danmakuComments, danmakuOffsetSecs.value)
  const prefsVisible = readDanmakuPrefs().visible
  // Serialize plugin.load() calls so overlapping async emit loops never duplicate danmaku.
  danmakuLoadChain = danmakuLoadChain
    .catch(() => {})
    .then(async () => {
      if (art !== currentArt || seq !== danmakuLoadSeq || !props.danmakuEnabled) return
      const activePlugin = getDanmakuPlugin(art)
      if (!activePlugin) return
      suppressDanmakuPrefPersist = true
      try {
        activePlugin.config({
          ...activePlugin.option,
          danmuku: shifted,
          visible: prefsVisible,
        })
      } catch {
      } finally {
        suppressDanmakuPrefPersist = false
      }
      if (seq !== danmakuLoadSeq || !props.danmakuEnabled) return
      await activePlugin.load()
      if (art !== currentArt || seq !== danmakuLoadSeq || !props.danmakuEnabled) return
      suppressDanmakuPrefPersist = true
      try {
        if (prefsVisible) activePlugin.show?.()
        else activePlugin.hide?.()
      } catch {
      } finally {
        suppressDanmakuPrefPersist = false
      }
    })
    .catch(() => {})
}

function syncDanmakuStatusSetting() {
  if (!art || !props.danmakuEnabled) return
  try {
    for (const entry of buildDanmakuSettings()) {
      if (art.setting.find(String(entry.name))) {
        art.setting.update(entry)
      } else {
        art.setting.add(entry)
      }
    }
  } catch {}
}

function formatTime(seconds: number): string {
  const s = Math.max(0, Math.round(seconds))
  const hours = Math.floor(s / 3600)
  const minutes = Math.floor((s % 3600) / 60)
  const rem = s % 60
  if (hours === 0) {
    return `${String(minutes).padStart(2, '0')}:${String(rem).padStart(2, '0')}`
  }
  return `${String(hours).padStart(2, '0')}:${String(minutes).padStart(2, '0')}:${String(rem).padStart(2, '0')}`
}

async function requestWakeLock() {
  try {
    const nav = navigator as Navigator & { wakeLock?: { request: (t: string) => Promise<WakeLockSentinelLike> } }
    if (nav.wakeLock && !wakeLock) {
      wakeLock = await nav.wakeLock.request('screen')
    }
  } catch {}
}

async function releaseWakeLock() {
  try {
    if (wakeLock) {
      await wakeLock.release()
      wakeLock = null
    }
  } catch {
    wakeLock = null
  }
}

function ensureRemotePlayback(video: HTMLVideoElement | null) {
  if (!video) return
  try {
    ;(video as any).disableRemotePlayback = false
    if (video.hasAttribute('disableRemotePlayback')) {
      video.removeAttribute('disableRemotePlayback')
    }
  } catch {}
}

function cleanupPlayer() {
  if (!art) return
  try {
    const video = art.video as VideoWithHls | undefined
    if (video?.hls) {
      video.hls.destroy()
      video.hls = undefined
    }
    art.destroy(false)
  } catch {}
  art = null
}

function buildSettings(): Setting[] {
  const list: Setting[] = []
  const subs = props.subtitles || []
  if (subs.length > 0) {
    const defaultSub = subs.find((s) => s.isDefault)
    list.push({
      name: 'emby-subtitle',
      html: '外挂字幕',
      icon: SUBTITLE_ICON_SVG,
      tooltip: defaultSub ? defaultSub.label : '关闭',
      selector: [
        {
          html: '关闭字幕',
          url: '',
          subType: '',
          default: !defaultSub,
        },
        ...subs.map((s) => ({
          html: s.label,
          url: s.url,
          subType: s.type,
          default: s.id === defaultSub?.id,
        })),
      ],
      onSelect(item) {
        if (!art) return item.html
        if (!item.url) {
          art.subtitle.show = false
          art.notice.show = '字幕已关闭'
          return '关闭'
        }
        art.subtitle.switch(String(item.url), {
          type: (item.subType as 'vtt' | 'srt' | 'ass') || 'vtt',
        })
        art.subtitle.show = true
        art.notice.show = `字幕：${item.html}`
        return item.html
      },
    })
  }

  list.push({
    name: 'emby-auto-skip',
    html: '自动跳过片头片尾',
    switch: autoSkipEnabled.value,
    onSwitch(item) {
      const next = !item.switch
      autoSkipEnabled.value = next
      try {
        localStorage.setItem(AUTO_SKIP_STORAGE_KEY, String(next))
      } catch {}
      if (art) {
        art.notice.show = next ? '已开启自动跳过片头片尾' : '已关闭自动跳过片头片尾'
      }
      return next
    },
  })

  if (props.danmakuEnabled) {
    list.push(...buildDanmakuSettings())
  }

  if (props.isAdmin) {
    const m = props.introMarker
    list.push(
      {
        name: 'emby-set-intro',
        html: '设为片头结束',
        icon: INTRO_ICON_SVG,
        tooltip: m?.intro_end_secs ? formatTime(m.intro_end_secs) : '未设置',
        onClick() {
          const cur = Math.round(art?.currentTime || 0)
          if (cur > 0) {
            emit('admin-set-intro', cur)
            if (art) art.notice.show = `已将片头结束设为 ${formatTime(cur)}`
            return formatTime(cur)
          }
          return '未设置'
        },
      },
      {
        name: 'emby-set-credits',
        html: '设为片尾开始',
        icon: CREDITS_ICON_SVG,
        tooltip: m?.credits_start_secs ? formatTime(m.credits_start_secs) : '未设置',
        onClick() {
          const cur = Math.round(art?.currentTime || 0)
          if (cur > 0) {
            emit('admin-set-credits', cur)
            if (art) art.notice.show = `已将片尾开始设为 ${formatTime(cur)}`
            return formatTime(cur)
          }
          return '未设置'
        },
      },
      {
        name: 'emby-clear-intro',
        html: '清除片头片尾',
        tooltip: m?.has_marker ? '清除' : '无标记',
        onClick() {
          emit('admin-clear-intro')
          if (art) art.notice.show = '已清除片头片尾标记'
          return '已清除'
        },
      },
    )
  }

  return list
}

function syncAdminIntroSettings() {
  if (!art || !props.isAdmin) return
  const m = props.introMarker
  try {
    art.setting.update({
      name: 'emby-set-intro',
      html: '设为片头结束',
      icon: INTRO_ICON_SVG,
      tooltip: m?.intro_end_secs ? formatTime(m.intro_end_secs) : '未设置',
    })
    art.setting.update({
      name: 'emby-set-credits',
      html: '设为片尾开始',
      icon: CREDITS_ICON_SVG,
      tooltip: m?.credits_start_secs ? formatTime(m.credits_start_secs) : '未设置',
    })
    art.setting.update({
      name: 'emby-clear-intro',
      html: '清除片头片尾',
      tooltip: m?.has_marker ? '清除' : '无标记',
    })
  } catch {}
}

function buildControls() {
  const controls: any[] = []

  if (props.hasNextEpisode) {
    controls.push({
      name: 'emby-next-episode',
      position: 'left',
      index: 13,
      html: NEXT_ICON_SVG,
      tooltip: '播放下一集',
      click() {
        emit('next-episode')
      },
    })
  }

  controls.push({
    name: 'emby-playback-rate',
    position: 'right',
    index: 15,
    html: formatRateLabel(lastPlaybackRate.value),
    tooltip: '播放速度',
    selector: PLAYBACK_RATES_DESC.map((rate) => ({
      html: rate === 1 ? '1.0x (正常)' : `${rate}x`,
      value: rate,
      default: Math.abs(rate - lastPlaybackRate.value) < 0.01,
    })),
    onSelect(item: any) {
      const nextRate = Number(item?.value || 1)
      if (art) {
        art.playbackRate = nextRate
      }
      return formatRateLabel(nextRate)
    },
  })

  if (props.showVersionInControl && props.versions && props.versions.length > 1) {
    const active = props.versions.find((v) => v.id === props.activeVersionId) || props.versions[0]
    controls.push({
      name: 'emby-version',
      position: 'right',
      index: 10,
      html: active ? active.label : '版本',
      tooltip: '切换版本',
      selector: props.versions.map((v) => ({
        html: v.label,
        default: v.id === active?.id,
        source: v.source,
      })),
      onSelect(item: any) {
        if (item?.source) {
          emit('select-version', item.source)
        }
        return item?.html || ''
      },
    })
  }

  return controls
}

function initPlayer() {
  if (!containerRef.value || !props.url) return

  cleanupPlayer()
  videoLoading.value = true
  pendingResume = props.resumeSeconds && props.resumeSeconds > 5 ? props.resumeSeconds : null
  autoSkippedIntro = false
  autoSkippedCredits = false
  lastSkipCheckAt = 0
  danmakuOffsetSecs.value = 0
  danmakuPluginAttached = Boolean(props.danmakuEnabled)

  Artplayer.PLAYBACK_RATE = [...PLAYBACK_RATES]
  Artplayer.USE_RAF = false
  Artplayer.FULLSCREEN_WEB_IN_BODY = true

  const subs = props.subtitles || []
  const defaultSub = subs.find((s) => s.isDefault)

  const instance = new Artplayer({
    container: containerRef.value,
    url: props.url,
    type: props.isHls ? 'm3u8' : '',
    poster: props.poster || '',
    volume: lastVolume.value,
    isLive: false,
    muted: false,
    autoplay: true,
    pip: true,
    autoSize: false,
    autoMini: false,
    screenshot: false,
    setting: true,
    loop: false,
    flip: false,
    playbackRate: true,
    aspectRatio: false,
    fullscreen: true,
    fullscreenWeb: true,
    subtitleOffset: subs.length > 0,
    miniProgressBar: false,
    mutex: true,
    playsInline: true,
    autoPlayback: false,
    airplay: true,
    theme: props.themeColor,
    lang: 'zh-cn',
    hotkey: false,
    fastForward: true,
    autoOrientation: true,
    lock: true,
    subtitle: defaultSub
      ? {
          url: defaultSub.url,
          type: defaultSub.type,
          encoding: 'utf-8',
          escape: true,
          style: {
            color: '#ffffff',
            fontSize: '20px',
            textShadow: '0 1px 4px rgba(0, 0, 0, 0.9)',
          },
        }
      : {
          url: '',
          encoding: 'utf-8',
          escape: true,
          style: {
            color: '#ffffff',
            fontSize: '20px',
            textShadow: '0 1px 4px rgba(0, 0, 0, 0.9)',
          },
        },
    customType: {
      m3u8(video: HTMLVideoElement, url: string) {
        const v = video as VideoWithHls
        if (v.hls) {
          v.hls.destroy()
          v.hls = undefined
        }
        if (Hls.isSupported()) {
          const hls = new Hls({
            debug: false,
            enableWorker: true,
            lowLatencyMode: false,
            maxBufferLength: 60,
            maxMaxBufferLength: 120,
            backBufferLength: 30,
            maxBufferSize: 100 * 1000 * 1000,
          })
          hls.loadSource(url)
          hls.attachMedia(v)
          v.hls = hls
          ensureRemotePlayback(v)

          hls.on(Hls.Events.ERROR, (_event, data) => {
            if (!data.fatal) return
            switch (data.type) {
              case Hls.ErrorTypes.NETWORK_ERROR:
                hls.startLoad()
                break
              case Hls.ErrorTypes.MEDIA_ERROR:
                hls.recoverMediaError()
                break
              default:
                hls.destroy()
                v.hls = undefined
                videoLoading.value = false
                emit('error')
                break
            }
          })
        } else if (v.canPlayType('application/vnd.apple.mpegurl')) {
          v.src = url
          ensureRemotePlayback(v)
        } else {
          videoLoading.value = false
          emit('error')
        }
      },
    },
    icons: {
      loading: LOADING_ICON_SVG,
    },
    plugins: props.danmakuEnabled ? [artplayerPluginDanmuku(buildDanmakuOption())] : [],
    settings: buildSettings(),
    controls: buildControls(),
  })

  art = instance
  ensureRemotePlayback(instance.video)
  try {
    if (instance.contextmenu.playbackRate) {
      instance.contextmenu.remove('playbackRate')
    }
  } catch {}
  if (props.danmakuEnabled) {
    bindDanmakuPersistence(instance)
    if (props.danmakuComments && props.danmakuComments.length > 0) {
      reloadDanmakuData()
    }
  }

  instance.on('ready', () => {
    if (!instance.video.paused) {
      requestWakeLock()
    }
  })

  instance.on('play', () => {
    requestWakeLock()
    emit('play')
  })

  instance.on('pause', () => {
    releaseWakeLock()
    emit('pause')
  })

  instance.on('video:volumechange', () => {
    lastVolume.value = instance.volume
    try {
      localStorage.setItem(VOLUME_STORAGE_KEY, String(instance.volume))
    } catch {}
  })

  instance.on('video:ratechange', () => {
    lastPlaybackRate.value = instance.playbackRate
    syncPlaybackRateControl(instance, instance.playbackRate)
    try {
      localStorage.setItem(RATE_STORAGE_KEY, String(instance.playbackRate))
    } catch {}
  })

  instance.on('video:canplay', () => {
    if (pendingResume !== null && pendingResume > 0) {
      const dur = instance.duration || 0
      let target = pendingResume
      if (dur > 0 && target >= dur - 10) {
        target = 0
      }
      if (target > 5) {
        try {
          instance.currentTime = target
        } catch {}
      }
      pendingResume = null
    }

    if (Math.abs(instance.volume - lastVolume.value) > 0.01) {
      instance.volume = lastVolume.value
    }
    if (Math.abs(instance.playbackRate - lastPlaybackRate.value) > 0.01) {
      instance.playbackRate = lastPlaybackRate.value
    }
    videoLoading.value = false
  })

  instance.on('video:timeupdate', () => {
    const currentTime = instance.currentTime || 0
    const duration = Number.isFinite(instance.duration) ? instance.duration : 0
    emit('timeupdate', { currentTime, duration })

    // Auto-skip intro / credits when user enabled auto-skip
    if (!autoSkipEnabled.value) return
    const m = props.introMarker
    if (!m || !m.has_marker) return
    const now = Date.now()
    if (now - lastSkipCheckAt < 1500) return
    lastSkipCheckAt = now

    if (
      !autoSkippedIntro &&
      m.intro_end_secs > m.intro_start_secs &&
      currentTime >= m.intro_start_secs &&
      currentTime < m.intro_end_secs
    ) {
      autoSkippedIntro = true
      instance.currentTime = m.intro_end_secs
      instance.notice.show = `已跳过片头 (${formatTime(m.intro_end_secs)})`
      return
    }

    if (!autoSkippedCredits && m.credits_start_secs > 0 && currentTime >= m.credits_start_secs) {
      autoSkippedCredits = true
      if (props.hasNextEpisode) {
        instance.notice.show = '已跳过片尾，即将播放下一集'
        emit('next-episode')
      } else {
        instance.notice.show = '片尾已开始'
      }
    }
  })

  instance.on('video:ended', () => {
    releaseWakeLock()
    emit('ended')
  })

  instance.on('video:error', () => {
    videoLoading.value = false
    if ((instance.currentTime || 0) <= 0) {
      emit('error')
    }
  })

  instance.on('error', () => {
    videoLoading.value = false
    if ((instance.currentTime || 0) <= 0) {
      emit('error')
    }
  })
}

function handleKeyDown(e: KeyboardEvent) {
  const target = e.target as HTMLElement | null
  if (
    target &&
    (target.tagName === 'INPUT' ||
      target.tagName === 'TEXTAREA' ||
      target.tagName === 'SELECT' ||
      target.isContentEditable)
  ) {
    return
  }

  // Alt + Left = Previous episode
  if (e.altKey && e.key === 'ArrowLeft') {
    if (props.hasPrevEpisode) {
      e.preventDefault()
      emit('prev-episode')
    }
    return
  }

  // Alt + Right = Next episode
  if (e.altKey && e.key === 'ArrowRight') {
    if (props.hasNextEpisode) {
      e.preventDefault()
      emit('next-episode')
    }
    return
  }

  if (!art) return

  if (!e.altKey && !e.ctrlKey && !e.metaKey && e.key === 'ArrowLeft') {
    e.preventDefault()
    art.currentTime = Math.max(0, (art.currentTime || 0) - 10)
    return
  }

  if (!e.altKey && !e.ctrlKey && !e.metaKey && e.key === 'ArrowRight') {
    e.preventDefault()
    const dur = Number.isFinite(art.duration) ? art.duration : Infinity
    art.currentTime = Math.min(dur, (art.currentTime || 0) + 10)
    return
  }

  if (!e.altKey && !e.ctrlKey && !e.metaKey && e.key === 'ArrowUp') {
    e.preventDefault()
    const nextVol = Math.min(1, Math.round((art.volume + 0.1) * 10) / 10)
    art.volume = nextVol
    art.notice.show = `音量: ${Math.round(nextVol * 100)}%`
    return
  }

  if (!e.altKey && !e.ctrlKey && !e.metaKey && e.key === 'ArrowDown') {
    e.preventDefault()
    const nextVol = Math.max(0, Math.round((art.volume - 0.1) * 10) / 10)
    art.volume = nextVol
    art.notice.show = `音量: ${Math.round(nextVol * 100)}%`
    return
  }

  if (!e.altKey && !e.ctrlKey && !e.metaKey && e.key === ' ') {
    e.preventDefault()
    art.toggle()
    return
  }

  if (!e.altKey && !e.ctrlKey && !e.metaKey && (e.key === 'f' || e.key === 'F')) {
    e.preventDefault()
    art.fullscreen = !art.fullscreen
  }
}

function handleVisibilityChange() {
  if (document.visibilityState === 'hidden') {
    releaseWakeLock()
  } else if (document.visibilityState === 'visible' && art && !art.video.paused) {
    requestWakeLock()
  }
}

function seekTo(seconds: number) {
  if (!art) return
  try {
    art.currentTime = seconds
  } catch {}
}

function showNotice(msg: string) {
  if (!art) return
  art.notice.show = msg
}

function getPlaybackState() {
  if (!art) {
    return { currentTime: 0, duration: 0, paused: true }
  }
  return {
    currentTime: Number.isFinite(art.currentTime) ? art.currentTime : 0,
    duration: Number.isFinite(art.duration) ? art.duration : 0,
    paused: art.video ? art.video.paused : true,
  }
}

defineExpose({
  seekTo,
  showNotice,
  getPlaybackState,
})

watch(
  () => [props.url, props.isHls] as const,
  ([nextUrl]) => {
    if (nextUrl) {
      initPlayer()
    } else {
      cleanupPlayer()
    }
  },
)

watch(
  () => props.themeColor,
  (nextColor) => {
    if (art && nextColor) {
      art.theme = nextColor
    }
  },
)

watch(
  () => props.hasNextEpisode,
  (hasNext) => {
    if (!art) return
    try {
      if (hasNext) {
        if (!art.controls['emby-next-episode']) {
          art.controls.add({
            name: 'emby-next-episode',
            position: 'left',
            index: 13,
            html: NEXT_ICON_SVG,
            tooltip: '播放下一集',
            click() {
              emit('next-episode')
            },
          })
        }
      } else if (art.controls['emby-next-episode']) {
        art.controls.remove('emby-next-episode')
      }
    } catch {}
  },
)

watch(
  () => props.introMarker,
  () => {
    syncAdminIntroSettings()
  },
  { deep: true },
)

watch(
  () => [props.danmakuEnabled, props.danmakuComments] as const,
  async ([enabled]) => {
    if (!enabled || !art) {
      clearDanmakuData()
      return
    }
    await ensureDanmakuPlugin()
    reloadDanmakuData()
    syncDanmakuStatusSetting()
  },
)

watch(
  () => props.danmakuStatusText,
  () => {
    syncDanmakuStatusSetting()
  },
)

onMounted(() => {
  document.addEventListener('keydown', handleKeyDown)
  document.addEventListener('visibilitychange', handleVisibilityChange)
  if (props.url) {
    initPlayer()
  }
})

onBeforeUnmount(() => {
  document.removeEventListener('keydown', handleKeyDown)
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  releaseWakeLock()
  cleanupPlayer()
})
</script>

<style scoped>
.art-host :deep(.art-video-player) {
  width: 100% !important;
  height: 100% !important;
  border-radius: 0.75rem;
}

.art-host.is-init-loading :deep(.art-loading) {
  display: none !important;
}
</style>
