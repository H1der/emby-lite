<template>
  <div class="glass-panel rounded-xl h-full flex flex-col overflow-hidden">
    <!-- Top Tabs: 选集 / 版本 -->
    <div class="flex border-b border-edge shrink-0">
      <button
        type="button"
        class="flex-1 py-2.5 px-4 text-sm font-semibold text-center transition cursor-pointer"
        :class="
          activeTab === 'episodes'
            ? 'text-brand border-b-2 border-[var(--accent)] bg-brand-soft'
            : 'text-ink-secondary hover:text-brand hover:bg-surface-hover'
        "
        @click="activeTab = 'episodes'"
      >
        选集
        <span class="text-xs font-normal text-ink-muted ml-1">({{ episodes.length }})</span>
      </button>
      <button
        v-if="mediaSources.length > 1"
        type="button"
        class="flex-1 py-2.5 px-4 text-sm font-semibold text-center transition cursor-pointer"
        :class="
          activeTab === 'versions'
            ? 'text-brand border-b-2 border-[var(--accent)] bg-brand-soft'
            : 'text-ink-secondary hover:text-brand hover:bg-surface-hover'
        "
        @click="activeTab = 'versions'"
      >
        版本
        <span class="text-xs font-normal text-ink-muted ml-1">({{ mediaSources.length }})</span>
      </button>
    </div>

    <!-- 选集 Tab -->
    <template v-if="activeTab === 'episodes'">
      <!-- Season Switcher (when multi-season) -->
      <div
        v-if="seasons.length > 1"
        class="flex items-center gap-1.5 px-3 pt-2.5 pb-2 overflow-x-auto scrollbar-none border-b border-edge shrink-0"
      >
        <button
          v-for="s in seasons"
          :key="s.Id"
          type="button"
          class="px-2.5 py-1 rounded-md text-xs font-semibold whitespace-nowrap shrink-0 transition"
          :class="
            s.Id === activeSeasonId
              ? 'accent-gradient'
              : 'glass-pill text-ink-secondary hover:text-brand'
          "
          :style="s.Id === activeSeasonId ? 'color: #fff' : undefined"
          @click="$emit('select-season', s.Id)"
        >
          {{ s.Name }}
        </button>
      </div>

      <!-- Pagination & Sort Header -->
      <div class="flex items-center justify-between gap-2 px-3 py-2 border-b border-edge shrink-0">
        <div
          v-if="pageCount > 1"
          class="flex items-center gap-1.5 overflow-x-auto scrollbar-none flex-1 min-w-0"
        >
          <button
            v-for="(label, idx) in pageLabels"
            :key="label"
            type="button"
            class="px-2 py-1 rounded-md text-xs font-medium whitespace-nowrap shrink-0 transition"
            :class="
              idx === displayPage
                ? 'bg-brand-soft text-brand font-semibold'
                : 'text-ink-secondary hover:text-brand hover:bg-surface-hover'
            "
            @click="selectPage(idx)"
          >
            {{ label }}
          </button>
        </div>
        <div v-else class="text-xs text-ink-muted truncate">
          共 {{ episodes.length }} 集
        </div>

        <button
          type="button"
          class="w-7 h-7 rounded-md flex items-center justify-center text-ink-secondary hover:text-brand hover:bg-surface-hover transition shrink-0"
          :title="descending ? '切换为正序' : '切换为倒序'"
          :aria-label="descending ? '切换为正序' : '切换为倒序'"
          @click="descending = !descending"
        >
          <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              stroke-width="2"
              d="M7 16V4m0 0L3 8m4-4l4 4m6 0v12m0 0l4-4m-4 4l-4-4"
            />
          </svg>
        </button>
      </div>

      <!-- Episode Grid / List -->
      <div class="flex-1 overflow-y-auto p-3">
        <div v-if="loadingEpisodes" class="py-8 text-center text-xs text-ink-muted">
          正在加载剧集列表...
        </div>
        <div v-else-if="visibleEpisodes.length === 0" class="py-8 text-center text-xs text-ink-muted">
          暂无可选剧集
        </div>
        <div v-else class="grid grid-cols-4 sm:grid-cols-6 lg:grid-cols-4 gap-2 content-start">
          <button
            v-for="ep in visibleEpisodes"
            :key="ep.Id"
            type="button"
            class="relative h-10 px-2 rounded-lg text-xs font-semibold font-mono flex items-center justify-center transition overflow-hidden"
            :class="
              ep.Id === currentItemId
                ? 'accent-gradient shadow-sm'
                : 'neu-inset text-ink hover:border-[var(--accent)] hover:text-brand'
            "
            :style="ep.Id === currentItemId ? 'color: #fff' : undefined"
            :title="episodeTooltip(ep)"
            :aria-current="ep.Id === currentItemId ? 'true' : undefined"
            @click="$emit('select-episode', ep)"
          >
            <span class="truncate">{{ episodeShortNum(ep) }}</span>
            <!-- Watched indicator dot -->
            <span
              v-if="ep.UserData?.Played && ep.Id !== currentItemId"
              class="absolute top-1 right-1 w-1.5 h-1.5 rounded-full"
              style="background: #10b981"
              aria-hidden="true"
            />
            <!-- Partial progress bar -->
            <span
              v-if="ep.UserData?.PlayedPercentage > 0 && !ep.UserData?.Played && ep.Id !== currentItemId"
              class="absolute bottom-0 left-0 h-0.5"
              :style="{
                width: `${Math.min(100, Math.round(ep.UserData.PlayedPercentage))}%`,
                background: 'var(--accent)',
              }"
              aria-hidden="true"
            />
          </button>
        </div>

        <!-- Current Episode Info Footer -->
        <div v-if="currentEpisode" class="mt-3 pt-3 border-t border-edge space-y-1">
          <div class="text-xs font-semibold text-ink truncate">
            {{ episodeTooltip(currentEpisode) }}
          </div>
          <p v-if="currentEpisode.Overview" class="text-[11px] text-ink-muted line-clamp-3 leading-relaxed">
            {{ currentEpisode.Overview }}
          </p>
        </div>
      </div>
    </template>

    <!-- 版本 Tab -->
    <div v-else class="flex-1 overflow-y-auto p-3 space-y-2">
      <button
        v-for="(src, idx) in mediaSources"
        :key="src.Id"
        type="button"
        class="w-full text-left p-2.5 rounded-lg border transition space-y-1.5"
        :class="
          src.Id === activeSourceId
            ? 'bg-brand-soft border-[var(--accent)]'
            : 'neu-inset border-edge hover:border-edge-strong hover:bg-surface-hover'
        "
        @click="$emit('select-source', src)"
      >
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-semibold text-ink truncate">
            {{ sourceLabel(src, idx) }}
          </span>
          <span
            v-if="src.Id === activeSourceId"
            class="px-1.5 py-0.5 rounded text-[10px] font-semibold shrink-0 accent-gradient"
            style="color: #fff"
          >
            当前
          </span>
        </div>
        <div class="flex flex-wrap items-center gap-1.5 text-[11px] text-ink-muted">
          <span v-if="src.Container" class="px-1.5 py-0.5 rounded glass-pill uppercase">
            {{ src.Container }}
          </span>
          <span v-if="src.VideoCodec" class="px-1.5 py-0.5 rounded glass-pill uppercase">
            {{ src.VideoCodec }}
          </span>
          <span v-if="src.HDRType && src.HDRType !== 'SDR'" class="px-1.5 py-0.5 rounded glass-pill uppercase">
            {{ src.HDRType }}
          </span>
          <span v-if="src.Size > 0">{{ formatSize(src.Size) }}</span>
        </div>
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'

const EPISODES_PER_PAGE = 50

const props = defineProps<{
  seasons: any[]
  activeSeasonId: string
  episodes: any[]
  loadingEpisodes?: boolean
  currentItemId: string
  mediaSources: any[]
  activeSourceId: string
  sourceLabel: (src: any, idx: number) => string
}>()

defineEmits<{
  (e: 'select-season', seasonId: string): void
  (e: 'select-episode', ep: any): void
  (e: 'select-source', src: any): void
}>()

const activeTab = ref<'episodes' | 'versions'>('episodes')
const descending = ref(false)
const currentPage = ref(0)

const pageCount = computed(() => Math.max(1, Math.ceil(props.episodes.length / EPISODES_PER_PAGE)))

const displayPage = computed(() => (descending.value ? pageCount.value - 1 - currentPage.value : currentPage.value))

const pageLabels = computed(() => {
  const ranges = Array.from({ length: pageCount.value }, (_, i) => {
    const start = i * EPISODES_PER_PAGE + 1
    const end = Math.min(start + EPISODES_PER_PAGE - 1, props.episodes.length)
    return { start, end }
  })
  if (descending.value) {
    return [...ranges].reverse().map(({ start, end }) => `${end}-${start}`)
  }
  return ranges.map(({ start, end }) => `${start}-${end}`)
})

function selectPage(idx: number) {
  currentPage.value = descending.value ? pageCount.value - 1 - idx : idx
}

const visibleEpisodes = computed(() => {
  const start = currentPage.value * EPISODES_PER_PAGE
  const slice = props.episodes.slice(start, start + EPISODES_PER_PAGE)
  return descending.value ? [...slice].reverse() : slice
})

const currentEpisode = computed(() => props.episodes.find((e) => e.Id === props.currentItemId) || null)

function episodeShortNum(ep: any): string {
  if (typeof ep?.IndexNumber === 'number' && ep.IndexNumber > 0) {
    return String(ep.IndexNumber)
  }
  const name = String(ep?.Name || '').trim()
  const m = name.match(/(?:第)?(\d+)(?:集|话)/)
  if (m) return m[1]
  return name || '?'
}

function episodeTooltip(ep: any): string {
  const num = typeof ep?.IndexNumber === 'number' ? `E${String(ep.IndexNumber).padStart(2, '0')}` : ''
  const name = String(ep?.Name || '').trim()
  return [num, name].filter(Boolean).join(' · ') || '未命名剧集'
}

function formatSize(bytes: number): string {
  const gb = bytes / (1024 * 1024 * 1024)
  if (gb >= 1) return `${gb.toFixed(1)} GB`
  return `${Math.round(bytes / (1024 * 1024))} MB`
}

// Keep pagination synced with currently playing episode.
watch(
  [() => props.currentItemId, () => props.episodes],
  () => {
    const idx = props.episodes.findIndex((e) => e.Id === props.currentItemId)
    if (idx >= 0) {
      currentPage.value = Math.floor(idx / EPISODES_PER_PAGE)
    } else {
      currentPage.value = 0
    }
  },
  { immediate: true },
)

watch(
  () => props.mediaSources.length,
  (len) => {
    if (len <= 1 && activeTab.value === 'versions') {
      activeTab.value = 'episodes'
    }
  },
)
</script>
