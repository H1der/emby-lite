<template>
  <n-modal
    :show="show"
    preset="card"
    title="搜索与切换弹幕"
    class="max-w-2xl w-full"
    @update:show="(v: boolean) => $emit('update:show', v)"
  >
    <div class="space-y-4">
      <!-- Current Match Summary -->
      <div class="rounded-xl neu-inset p-3 flex flex-wrap items-center justify-between gap-2 text-xs">
        <div class="min-w-0 space-y-0.5">
          <div class="font-semibold text-ink truncate">
            <template v-if="currentMatched">
              当前弹幕：{{ currentAnimeTitle || '已匹配' }}
              <span v-if="currentEpisodeTitle" class="text-ink-secondary font-normal">
                · {{ currentEpisodeTitle }}
              </span>
            </template>
            <template v-else>
              当前尚未匹配到弹幕
            </template>
          </div>
          <div class="text-ink-muted flex flex-wrap items-center gap-2">
            <span v-if="currentMatched">已加载 {{ commentCount }} 条</span>
            <span v-if="bindingScope === 'season'" class="text-brand font-medium">已绑定整季</span>
            <span v-else-if="bindingScope === 'item'" class="text-brand font-medium">已绑定单集/影片</span>
            <span v-else-if="currentMatched">自动匹配</span>
          </div>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <n-button
            v-if="currentMatched"
            size="tiny"
            secondary
            :loading="busy"
            @click="$emit('refresh')"
          >
            跳过缓存重拉
          </n-button>
          <n-button
            v-if="bindingScope"
            size="tiny"
            type="warning"
            secondary
            :loading="busy"
            @click="$emit('clear-binding')"
          >
            恢复自动匹配
          </n-button>
        </div>
      </div>

      <!-- Search Input Bar -->
      <div class="flex items-center gap-2">
        <n-input
          v-model:value="keyword"
          size="small"
          clearable
          placeholder="输入片名、番剧名或剧集名搜索弹幕库..."
          aria-label="搜索弹幕关键词"
          @keyup.enter="runSearch"
        />
        <n-button size="small" type="primary" :loading="searching" @click="runSearch">
          搜索
        </n-button>
      </div>

      <!-- Season Binding Toggle (for TV episodes) -->
      <div v-if="isEpisode" class="flex items-center justify-between gap-2 text-xs">
        <n-checkbox v-model:checked="bindSeason">
          同时绑定到本季全部剧集（切换同季其他集数时自动按集号匹配弹幕）
        </n-checkbox>
      </div>

      <!-- Search Results -->
      <div class="max-h-[55vh] overflow-y-auto space-y-2.5 pr-1">
        <div v-if="searching" class="py-10 text-center text-xs text-ink-muted">
          正在检索弹幕库...
        </div>
        <div v-else-if="searchError" class="py-8 text-center text-xs text-ink-secondary">
          检索失败：{{ searchError }}
        </div>
        <div v-else-if="searched && results.length === 0" class="py-10 text-center text-xs text-ink-muted">
          未找到匹配的弹幕作品，可尝试简化片名或换用中文/原名搜索
        </div>
        <div v-else-if="results.length > 0" class="space-y-2.5">
          <div
            v-for="anime in results"
            :key="anime.anime_id"
            class="glass-card rounded-xl p-3 space-y-2"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="min-w-0">
                <div class="text-sm font-semibold text-ink truncate">
                  {{ anime.anime_title }}
                </div>
                <div class="text-[11px] text-ink-muted flex items-center gap-2 mt-0.5">
                  <span v-if="anime.type_description || anime.type">
                    {{ anime.type_description || anime.type }}
                  </span>
                  <span>ID: {{ anime.anime_id }}</span>
                  <span v-if="anime.episodes?.length">{{ anime.episodes.length }} 集</span>
                </div>
              </div>
              <n-button
                size="tiny"
                secondary
                :loading="loadingBangumiId === anime.anime_id"
                @click="toggleExpand(anime)"
              >
                {{ expandedAnimeId === anime.anime_id ? '收起剧集' : '选择剧集' }}
              </n-button>
            </div>

            <!-- Episodes List -->
            <div
              v-if="expandedAnimeId === anime.anime_id"
              class="pt-2 border-t border-edge space-y-1.5"
            >
              <div
                v-if="getAnimeEpisodes(anime).length === 0"
                class="py-3 text-center text-xs text-ink-muted"
              >
                暂无可选分集
              </div>
              <div v-else class="grid grid-cols-1 sm:grid-cols-2 gap-1.5 max-h-56 overflow-y-auto">
                <button
                  v-for="ep in getAnimeEpisodes(anime)"
                  :key="ep.episode_id"
                  type="button"
                  class="px-2.5 py-2 rounded-lg text-left text-xs transition flex items-center justify-between gap-2"
                  :class="
                    ep.episode_id === currentEpisodeId
                      ? 'bg-brand-soft border border-[var(--accent)] text-brand font-semibold'
                      : 'neu-inset text-ink hover:border-[var(--accent)] hover:text-brand'
                  "
                  :disabled="busy"
                  @click="selectEpisode(anime, ep)"
                >
                  <span class="truncate">{{ ep.episode_title || `第 ${ep.episode_number || '?'} 集` }}</span>
                  <span v-if="ep.episode_id === currentEpisodeId" class="text-[10px] shrink-0">当前</span>
                </button>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </n-modal>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { NButton, NCheckbox, NInput, NModal } from 'naive-ui'
import { getDanmakuBangumi, isPluginDisabledError, searchDanmaku } from '../api/client'

export interface DanmakuSearchEpisode {
  episode_id: number
  episode_title: string
  episode_number?: string
}

export interface DanmakuSearchAnime {
  anime_id: number
  anime_title: string
  type?: string
  type_description?: string
  episodes: DanmakuSearchEpisode[]
}

const props = defineProps<{
  show: boolean
  defaultKeyword: string
  isEpisode: boolean
  currentMatched: boolean
  currentAnimeTitle?: string
  currentEpisodeId?: number
  currentEpisodeTitle?: string
  bindingScope?: string
  commentCount: number
  busy?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:show', v: boolean): void
  (
    e: 'select',
    payload: {
      scope: 'item' | 'season'
      anime_id: number
      anime_title: string
      episode_id: number
      episode_title: string
    },
  ): void
  (e: 'clear-binding'): void
  (e: 'refresh'): void
  (e: 'plugin-disabled'): void
}>()

const keyword = ref('')
const searching = ref(false)
const searched = ref(false)
const searchError = ref('')
const results = ref<DanmakuSearchAnime[]>([])
const bindSeason = ref(true)
const expandedAnimeId = ref<number | null>(null)
const loadingBangumiId = ref<number | null>(null)
const bangumiEpisodesMap = ref<Record<number, DanmakuSearchEpisode[]>>({})

function getAnimeEpisodes(anime: DanmakuSearchAnime): DanmakuSearchEpisode[] {
  return bangumiEpisodesMap.value[anime.anime_id] || anime.episodes || []
}

async function runSearch() {
  const q = keyword.value.trim()
  if (!q) return
  searching.value = true
  searched.value = true
  searchError.value = ''
  expandedAnimeId.value = null
  try {
    const res = await searchDanmaku(q)
    results.value = Array.isArray(res?.animes) ? res.animes : []
    if (results.value.length === 1) {
      expandedAnimeId.value = results.value[0].anime_id
    }
  } catch (e: any) {
    results.value = []
    if (isPluginDisabledError(e)) {
      searchError.value = '弹幕插件当前已禁用，请先在管理后台「插件管理」中启用 Web 弹幕'
      emit('plugin-disabled')
      return
    }
    searchError.value = e?.message || '弹幕搜索失败'
  } finally {
    searching.value = false
  }
}

async function toggleExpand(anime: DanmakuSearchAnime) {
  if (expandedAnimeId.value === anime.anime_id) {
    expandedAnimeId.value = null
    return
  }
  expandedAnimeId.value = anime.anime_id
  if ((!anime.episodes || anime.episodes.length === 0) && !bangumiEpisodesMap.value[anime.anime_id]) {
    loadingBangumiId.value = anime.anime_id
    try {
      const detail = await getDanmakuBangumi(anime.anime_id)
      if (Array.isArray(detail?.episodes)) {
        bangumiEpisodesMap.value = {
          ...bangumiEpisodesMap.value,
          [anime.anime_id]: detail.episodes,
        }
      }
    } catch (e: any) {
      if (isPluginDisabledError(e)) {
        emit('plugin-disabled')
        return
      }
      // keep fallback list for other errors; plugin disable is surfaced to parent
    } finally {
      loadingBangumiId.value = null
    }
  }
}

function selectEpisode(anime: DanmakuSearchAnime, ep: DanmakuSearchEpisode) {
  emit('select', {
    scope: props.isEpisode && bindSeason.value ? 'season' : 'item',
    anime_id: anime.anime_id,
    anime_title: anime.anime_title,
    episode_id: ep.episode_id,
    episode_title: ep.episode_title,
  })
}

watch(
  () => props.show,
  (visible) => {
    if (visible) {
      bindSeason.value = props.isEpisode
      if (props.defaultKeyword && keyword.value !== props.defaultKeyword) {
        keyword.value = props.defaultKeyword
      }
      if (keyword.value.trim() && results.value.length === 0) {
        runSearch()
      }
    }
  },
)
</script>
