<template>
  <router-link
    :to="{ name: 'item', params: { id: item.Id } }"
    class="glass-card glass-card-interactive group block rounded-xl overflow-hidden p-1.5 select-none"
    :class="compact ? 'p-1' : 'p-1.5'"
  >
    <div class="relative aspect-video rounded-lg overflow-hidden bg-[var(--surface-sunken)]">
      <img
        v-if="imageUrl"
        :src="imageUrl"
        :alt="title"
        loading="lazy"
        decoding="async"
        class="w-full h-full object-cover group-hover:scale-[1.05] transition duration-500 ease-out"
      />
      <div
        v-else
        class="w-full h-full flex flex-col items-center justify-center text-ink-muted text-xs px-3 text-center gap-2 bg-[var(--surface-sunken)]"
      >
        <span class="text-2xl opacity-55" aria-hidden="true">🎬</span>
        <span class="line-clamp-3 font-medium">{{ title }}</span>
      </div>

      <!-- Bottom vignette for text & progress readability -->
      <div
        class="absolute inset-x-0 bottom-0 h-16 pointer-events-none"
        style="background: linear-gradient(to top, rgba(0, 0, 0, 0.7), rgba(0, 0, 0, 0.2) 55%, transparent)"
      ></div>

      <!-- Hover play orb -->
      <div
        class="absolute inset-0 bg-[var(--overlay-strong)] opacity-0 group-hover:opacity-100 transition-opacity duration-300 flex items-center justify-center pointer-events-none"
      >
        <div
          class="w-11 h-11 rounded-full bg-[var(--surface)] border border-[var(--border)] flex items-center justify-center text-[var(--accent)] scale-90 group-hover:scale-100 transition-transform duration-300"
        >
          <svg
            class="w-5 h-5 translate-x-0.5"
            viewBox="0 0 24 24"
            fill="currentColor"
            aria-hidden="true"
            focusable="false"
          >
            <path d="M8 5.14v14l11-7-11-7z" />
          </svg>
        </div>
      </div>

      <!-- Watched / Favorite badges -->
      <div class="absolute top-2 left-2 flex items-center gap-1">
        <span
          v-if="item.UserData?.Played"
          class="px-1.5 py-0.5 rounded-lg text-xs font-semibold"
          style="background: #059669; color: #fff"
        >
          已看
        </span>
        <span
          v-if="item.UserData?.IsFavorite"
          class="w-5 h-5 rounded-lg text-xs flex items-center justify-center"
          style="background: #e11d48; color: #fff"
          role="img"
          aria-label="已收藏"
        >
          <IconHeart class="w-3 h-3" fill="currentColor" aria-hidden="true" />
        </span>
      </div>

      <!-- Rating pill -->
      <div
        v-if="item.CommunityRating"
        class="absolute top-2 right-2 px-1.5 py-0.5 rounded-lg bg-[var(--surface)] border border-[var(--border)] text-[var(--text-secondary)] text-[11px] font-bold"
      >
        ★ {{ Number(item.CommunityRating).toFixed(1) }}
      </div>

      <!-- Episode pill -->
      <div
        v-if="episodeLabel"
        class="absolute bottom-2 left-2 px-1.5 py-0.5 rounded-md text-[11px] font-medium"
        style="background: rgba(0, 0, 0, 0.62); color: #fff"
      >
        {{ episodeLabel }}
      </div>

      <!-- Playback progress bar -->
      <div
        v-if="progressPct > 0 && !item.UserData?.Played"
        class="absolute bottom-0 inset-x-0 h-1.5"
        style="background: rgba(0, 0, 0, 0.35)"
      >
        <div
          class="h-full rounded-r-full"
          :style="{ width: `${progressPct}%`, background: 'linear-gradient(90deg, #0ea5e9, #6366f1)' }"
        ></div>
      </div>
    </div>

    <div class="px-1.5 pt-2 pb-1">
      <div class="text-sm font-semibold truncate text-ink leading-snug" :title="title">
        {{ title }}
      </div>
      <div class="text-xs text-ink-muted mt-0.5 flex items-center justify-between gap-1.5">
        <span class="truncate">
          {{ subtitleLeft }}
        </span>
        <span
          v-if="typeBadge"
          class="shrink-0 px-1.5 py-0.5 rounded-md text-xs font-medium bg-[var(--accent-soft)] text-[var(--accent)]"
        >
          {{ typeBadge }}
        </span>
      </div>
    </div>
  </router-link>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import IconHeart from '~icons/lucide/heart'
import { itemImageUrl } from '../api/client'

const props = withDefaults(defineProps<{ item: any; compact?: boolean }>(), {
  compact: false,
})

function firstTag(value: any): string {
  if (Array.isArray(value) && value.length > 0) return String(value[0] || '')
  return ''
}

const isEpisode = computed(() => props.item?.Type === 'Episode')

// Episode stills (16:9) are the natural landscape art; fall back to the
// series backdrop / poster, then to the movie backdrop / poster.
const imageUrl = computed(() => {
  const it = props.item
  if (!it) return ''
  const ownPrimary = it.ImageTags?.Primary
  if (isEpisode.value) {
    if (ownPrimary) return itemImageUrl(it.Id, 'Primary', ownPrimary, 640)
    const backdropTag = firstTag(it.ParentBackdropImageTags)
    const backdropItem = it.ParentBackdropItemId || it.SeriesId
    if (backdropTag && backdropItem) return itemImageUrl(backdropItem, 'Backdrop', backdropTag, 640)
    if (it.SeriesId && it.SeriesPrimaryImageTag) {
      return itemImageUrl(it.SeriesId, 'Primary', it.SeriesPrimaryImageTag, 640)
    }
    return ''
  }
  const ownBackdrop = firstTag(it.BackdropImageTags)
  if (ownBackdrop) return itemImageUrl(it.Id, 'Backdrop', ownBackdrop, 640)
  if (ownPrimary) return itemImageUrl(it.Id, 'Primary', ownPrimary, 640)
  return ''
})

const progressPct = computed(() => {
  const p = props.item?.UserData?.PlayedPercentage
  return typeof p === 'number' && p > 0 ? Math.min(100, Math.round(p)) : 0
})

const title = computed(() => {
  const it = props.item
  if (!it) return ''
  if (isEpisode.value && it.SeriesName) return it.SeriesName
  return it.Name || ''
})

const episodeLabel = computed(() => {
  const it = props.item
  if (!isEpisode.value) return ''
  if (it.ParentIndexNumber === undefined || it.IndexNumber === undefined) return ''
  return `S${String(it.ParentIndexNumber).padStart(2, '0')}E${String(it.IndexNumber).padStart(2, '0')}`
})

const subtitleLeft = computed(() => {
  const it = props.item
  if (!it) return ''
  if (isEpisode.value) {
    const name = String(it.Name || '').trim()
    const label = episodeLabel.value
    if (name && name !== label) return name
    if (it.SeriesName) return it.SeriesName
    return label
  }
  if (it.ProductionYear) return String(it.ProductionYear)
  if (it.Type === 'Series') return '剧集'
  if (it.Type === 'Movie') return '电影'
  return ''
})

const typeBadge = computed(() => {
  if (props.item?.Type === 'Series') return '剧集'
  if (props.item?.Type === 'Movie') return '电影'
  return ''
})
</script>
