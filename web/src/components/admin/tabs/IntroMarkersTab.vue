<template>
  <div class="space-y-6 mx-auto w-full max-w-5xl">
    <!-- Intro / Credits Markers -->
    <n-card size="small" title="片头 / 片尾跳过标记（Emby 客户端 + Web 播放器）">
      <template #header-extra>
        <div class="flex items-center gap-1.5">
          <n-tag v-if="markerTotal > 0" size="tiny" :bordered="false">{{ markerTotal }} 条</n-tag>
          <n-button size="tiny" type="primary" @click="openIntroModal">+ 新增标记</n-button>
        </div>
      </template>

      <!-- Search & filters: find one show's rules instead of scrolling a raw ID list. -->
      <div class="space-y-2 mb-3">
        <div class="flex flex-wrap items-center gap-2">
          <n-input
            v-model:value="markerFilters.q"
            size="small"
            clearable
            placeholder="搜索剧集名 / 单集名 / ID"
            aria-label="搜索跳过标记"
            style="min-width: 180px; flex: 1 1 180px"
            @keyup.enter="reloadMarkers(0)"
            @clear="reloadMarkers(0)"
          />
          <n-select
            v-model:value="markerFilters.scope"
            size="small"
            :options="markerScopeOptions"
            aria-label="标记范围"
            style="width: 116px"
            @update:value="reloadMarkers(0)"
          />
          <n-select
            v-model:value="markerFilters.source"
            size="small"
            :options="markerSourceOptions"
            aria-label="标记来源"
            style="width: 126px"
            @update:value="reloadMarkers(0)"
          />
          <n-select
            v-model:value="markerFilters.library_id"
            size="small"
            clearable
            :options="libraryOptions"
            aria-label="限定媒体库"
            placeholder="全部媒体库"
            style="width: 140px"
            @update:value="reloadMarkers(0)"
          />
          <n-button size="small" secondary :loading="loadingMarkers" @click="reloadMarkers(0)">查询</n-button>
        </div>
        <div v-if="markerFiltersActive" class="flex items-center gap-2 text-xs text-ink-muted">
          <span>已筛选出 {{ markerTotal }} 条</span>
          <n-button size="tiny" quaternary type="primary" @click="resetMarkerFilters">清除筛选</n-button>
        </div>
      </div>

      <div v-if="loadingMarkers && markers.length === 0" class="py-8 text-center text-sm text-ink-muted">加载中…</div>
      <div v-else-if="markers.length === 0" class="py-8 text-center text-sm text-ink-muted">
        {{ markerFiltersActive ? '没有符合条件的跳过标记，试试清除筛选条件。' : '暂无跳过标记（可按剧集批量配置整季，或按单集精确配置）' }}
      </div>
      <div v-else class="space-y-2.5 max-h-96 overflow-y-auto">
        <div
          v-for="m in markers"
          :key="m.id"
          class="rounded-2xl neu-inset p-3.5 flex items-start justify-between gap-3"
        >
          <div class="text-xs space-y-1 min-w-0">
            <div class="flex flex-wrap items-center gap-1.5">
              <span class="text-ink font-semibold truncate">{{ m.title }}</span>
              <n-tag size="tiny" :type="scopeTagType(m.scope)" :bordered="false">{{ scopeLabel(m.scope) }}</n-tag>
              <n-tag v-if="m.source" size="tiny" :bordered="false">{{ sourceLabel(m.source) }}</n-tag>
            </div>
            <div class="text-ink-muted">
              <template v-if="m.has_intro">
                片头：{{ (m.intro_start_ticks / 1e7).toFixed(1) }}s → {{ (m.intro_end_ticks / 1e7).toFixed(1) }}s
              </template>
              <template v-else>片头：未设置</template>
              <template v-if="m.has_credits"> · 片尾：{{ (m.credits_start_ticks / 1e7).toFixed(1) }}s</template>
            </div>
            <div class="text-ink-muted truncate">
              <span v-if="m.library_name">{{ m.library_name }}</span>
              <span v-if="m.library_name && markerIdHint(m)" class="px-1">·</span>
              <span class="font-mono text-[11px]">{{ markerIdHint(m) }}</span>
            </div>
          </div>
          <n-button size="tiny" type="error" quaternary @click="deleteMarker(m.id)">删除</n-button>
        </div>
      </div>

      <div v-if="markerTotal > markerPageSize" class="flex items-center justify-between gap-2 mt-3 text-xs text-ink-muted">
        <span>第 {{ markerPageStart + 1 }}–{{ Math.min(markerPageStart + markerPageSize, markerTotal) }} 条，共 {{ markerTotal }} 条</span>
        <div class="flex items-center gap-1.5">
          <n-button size="tiny" secondary :disabled="markerOffset === 0" @click="reloadMarkers(markerOffset - markerPageSize)">
            上一页
          </n-button>
          <n-button size="tiny" secondary :disabled="!markerHasMore" @click="reloadMarkers(markerOffset + markerPageSize)">
            下一页
          </n-button>
        </div>
      </div>
    </n-card>

    <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl neu-inset px-3.5 py-2.5 text-xs text-ink-muted">
      <span>片头 / 片尾自动检测、在线片头库与播放行为打标已归入 MediaInfoKeeper 插件。</span>
      <router-link
        to="/admin/plugins/mediainfo-keeper?tab=intro-detect"
        class="font-medium text-[var(--accent)] hover:underline"
      >
        前往 MediaInfoKeeper → 片头片尾自动检测
      </router-link>
    </div>

    <!-- Intro Marker Modal -->
    <n-modal
      v-model:show="showIntroModal"
      preset="card"
      title="新增片头 / 片尾跳过标记"
      class="max-w-lg max-h-[85vh] overflow-y-auto"
    >
      <n-form label-placement="top" size="small" @submit.prevent="saveIntro">
        <n-form-item label="搜索剧集 / 电影 / 单集">
          <div class="w-full space-y-2">
            <n-input
              v-model:value="targetQuery"
              clearable
              placeholder="输入名称搜索，例如：斗罗大陆"
              aria-label="搜索标记目标"
              :loading="searchingTargets"
              @keyup.enter="runTargetSearch"
              @clear="clearTarget"
            />
            <div class="flex flex-wrap items-center gap-1.5">
              <n-button size="tiny" secondary :loading="searchingTargets" @click="runTargetSearch">搜索</n-button>
              <n-button size="tiny" quaternary @click="toggleManualId">直接填写 ID</n-button>
              <span class="text-xs text-ink-muted">或按名称选择目标条目</span>
            </div>
            <div v-if="targetResults.length > 0" class="max-h-56 overflow-y-auto space-y-1.5">
              <button
                v-for="t in targetResults"
                :key="t.id"
                type="button"
                class="w-full text-left px-2.5 py-2 rounded-xl neu-inset text-xs transition"
                :class="introForm.item_id === t.id || introForm.series_id === t.id ? 'ring-1 ring-[var(--accent)]' : ''"
                @click="selectTarget(t)"
              >
                <div class="font-semibold text-ink truncate">{{ t.label }}</div>
                <div class="text-ink-muted truncate">
                  <span v-if="t.library_name">{{ t.library_name }} · </span>
                  <span class="font-mono">{{ t.id }}</span>
                </div>
              </button>
            </div>
            <div v-else-if="targetSearched && !searchingTargets" class="text-xs text-ink-muted">
              没有匹配的剧集或单集，请换个关键词。
            </div>
          </div>
        </n-form-item>

        <div v-if="selectedTarget" class="rounded-xl neu-inset px-3 py-2 mb-3 text-xs space-y-0.5">
          <div class="text-ink font-semibold">已选择：{{ selectedTarget.label }}</div>
          <div class="text-ink-muted">
            生效范围：{{ scopeLabel(selectedTargetScope) }}
            <span v-if="selectedTargetScope === 'season'"> · 第 {{ introForm.season_num }} 季全部单集</span>
          </div>
        </div>

        <n-form-item v-if="selectedTargetScope === 'season'" label="季号（整季生效）">
          <div class="w-full space-y-1.5">
            <n-select
              v-if="seasonOptions.length > 0"
              :value="introForm.season_num"
              size="small"
              :options="seasonOptions"
              aria-label="季号"
              @update:value="introForm.season_num = $event"
            />
            <n-input-number
              v-else
              v-model:value="introForm.season_num"
              aria-label="季号"
              :min="0"
              :max="99"
              class="w-full"
            />
            <div v-if="seasonOptions.length === 0" class="text-xs text-ink-muted">
              未找到该剧的分季信息，请手动填写季号。
            </div>
          </div>
        </n-form-item>

        <div v-if="manualIdMode" class="grid grid-cols-1 gap-2 mb-3">
          <n-form-item label="剧集 ID（按整季生效，与单集 ID 二选一）">
            <n-input v-model:value="introForm.series_id" aria-label="剧集 ID" placeholder="可在剧集详情页 URL 获取" />
          </n-form-item>
          <n-form-item label="或指定单集 / 电影 ID（优先于整季规则）">
            <n-input v-model:value="introForm.item_id" aria-label="单集 / 电影 ID" placeholder="留空表示按剧集+季生效" />
          </n-form-item>
        </div>

        <div class="grid grid-cols-3 gap-2">
          <n-form-item label="片头开始(秒)">
            <n-input-number v-model:value="introForm.intro_start_secs" aria-label="片头开始（秒）" :min="0" class="w-full" />
          </n-form-item>
          <n-form-item label="片头结束(秒)">
            <n-input-number v-model:value="introForm.intro_end_secs" aria-label="片头结束（秒）" :min="0" class="w-full" />
          </n-form-item>
          <n-form-item label="片尾开始(秒)">
            <n-input-number
              v-model:value="introForm.credits_start_secs"
              aria-label="片尾开始（秒）"
              :min="0"
              class="w-full"
            />
          </n-form-item>
        </div>
        <n-button type="primary" block attr-type="submit" :loading="savingMarker">保存跳过标记</n-button>
      </n-form>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  NButton, NCard, NForm, NFormItem, NInput, NInputNumber, NModal, NSelect, NTag, useMessage,
} from 'naive-ui'
import {
  deleteIntroMarker,
  getIntroMarkerSeasons,
  getIntroMarkerSources,
  listIntroMarkers,
  searchIntroMarkerTargets,
  upsertIntroMarker,
} from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'
import { useAdminData } from '../../../composables/useAdminData'

const message = useMessage()
const { confirmAction } = useConfirm()
const { libraryOptions } = useAdminData()

const markers = ref<any[]>([])
const showIntroModal = ref(false)
const introForm = reactive({
  series_id: '',
  season_num: 1,
  item_id: '',
  intro_start_secs: 0,
  intro_end_secs: 90,
  credits_start_secs: 0,
})

const loadingMarkers = ref(false)
const markerTotal = ref(0)
const markerOffset = ref(0)
const markerHasMore = ref(false)
const markerPageSize = 20
const markerFilters = reactive({ q: '', scope: 'all', source: 'all', library_id: null as string | null })
const markerSources = ref<string[]>([])

const markerFiltersActive = computed(
  () =>
    Boolean(markerFilters.q.trim()) ||
    markerFilters.scope !== 'all' ||
    markerFilters.source !== 'all' ||
    Boolean(markerFilters.library_id),
)
const markerPageStart = computed(() => (markerTotal.value === 0 ? 0 : markerOffset.value))

const markerScopeOptions = [
  { label: '全部范围', value: 'all' },
  { label: '整季规则', value: 'season' },
  { label: '单集规则', value: 'episode' },
  { label: '电影规则', value: 'movie' },
]
const markerSourceOptions = computed(() => [
  { label: '全部来源', value: 'all' },
  ...markerSources.value.map((s) => ({ label: sourceLabel(s), value: s })),
])

const sourceLabels: Record<string, string> = {
  manual: '手动',
  audio_fingerprint: '音频指纹',
  chapter_map: '内嵌章节',
  theintrodb: 'TheIntroDB',
  introdb: 'IntroDB',
  play_behavior: '播放行为',
  nfo: 'NFO',
  imported: '迁移导入',
}
function sourceLabel(source?: string): string {
  if (!source) return ''
  return sourceLabels[source] || source
}

function scopeLabel(scope?: string): string {
  switch (scope) {
    case 'season':
      return '整季规则'
    case 'episode':
      return '单集规则'
    case 'movie':
      return '电影规则'
    default:
      return '未知范围'
  }
}
function scopeTagType(scope?: string): 'info' | 'success' | 'warning' | 'default' {
  switch (scope) {
    case 'season':
      return 'info'
    case 'episode':
      return 'success'
    case 'movie':
      return 'warning'
    default:
      return 'default'
  }
}

function markerIdHint(m: any): string {
  if (m.scope === 'season') return `剧集 ${m.series_id || '—'}`
  return `条目 ${m.item_id || '—'}`
}

const targetQuery = ref('')
const targetResults = ref<any[]>([])
const searchingTargets = ref(false)
const targetSearched = ref(false)
const selectedTarget = ref<any>(null)
const manualIdMode = ref(false)
const savingMarker = ref(false)

const selectedTargetScope = computed(() => {
  const t = selectedTarget.value
  if (!t) {
    if (introForm.item_id.trim()) return 'episode'
    return 'season'
  }
  return t.type === 'Series' ? 'season' : t.type === 'Movie' ? 'movie' : 'episode'
})

const seasonOptions = ref<{ label: string; value: number }[]>([])

async function loadSeasons(seriesId: string) {
  seasonOptions.value = []
  if (!seriesId) return
  try {
    const res = await getIntroMarkerSeasons(seriesId)
    const rows = res.items || []
    seasonOptions.value = rows.map((r: any) => ({
      label: r.label || `第 ${r.season_num} 季`,
      value: Number(r.season_num),
    }))
    if (seasonOptions.value.length > 0 && !seasonOptions.value.some((o) => o.value === introForm.season_num)) {
      introForm.season_num = seasonOptions.value[0].value
    }
  } catch {
    seasonOptions.value = []
  }
}

async function load() {
  await Promise.all([reloadMarkers(0), loadMarkerSources()])
}

async function reloadMarkers(offset = markerOffset.value) {
  loadingMarkers.value = true
  try {
    const res = await listIntroMarkers({
      q: markerFilters.q,
      scope: markerFilters.scope,
      source: markerFilters.source,
      library_id: markerFilters.library_id || 'all',
      offset,
      limit: markerPageSize,
    })
    markers.value = res.items || []
    markerTotal.value = Number(res.total ?? markers.value.length)
    markerOffset.value = Number(res.offset ?? offset)
    markerHasMore.value = Boolean(res.has_more)
  } catch (e: any) {
    markers.value = []
    markerTotal.value = 0
    markerHasMore.value = false
    message.error(e.message || '加载跳过标记失败')
  } finally {
    loadingMarkers.value = false
  }
}

async function loadMarkerSources() {
  try {
    const res = await getIntroMarkerSources()
    markerSources.value = res.items || []
  } catch {
    markerSources.value = []
  }
}

function resetMarkerFilters() {
  markerFilters.q = ''
  markerFilters.scope = 'all'
  markerFilters.source = 'all'
  markerFilters.library_id = null
  reloadMarkers(0)
}

function openIntroModal() {
  introForm.series_id = ''
  introForm.item_id = ''
  introForm.season_num = 1
  introForm.intro_start_secs = 0
  introForm.intro_end_secs = 90
  introForm.credits_start_secs = 0
  targetQuery.value = ''
  targetResults.value = []
  targetSearched.value = false
  selectedTarget.value = null
  manualIdMode.value = false
  seasonOptions.value = []
  showIntroModal.value = true
}

function toggleManualId() {
  manualIdMode.value = !manualIdMode.value
}

function clearTarget() {
  selectedTarget.value = null
  targetResults.value = []
  targetSearched.value = false
  introForm.series_id = ''
  introForm.item_id = ''
}

async function runTargetSearch() {
  const q = targetQuery.value.trim()
  if (!q) {
    targetResults.value = []
    targetSearched.value = false
    return
  }
  searchingTargets.value = true
  try {
    const res = await searchIntroMarkerTargets(q)
    targetResults.value = res.items || []
    targetSearched.value = true
  } catch (e: any) {
    message.error(e.message || '搜索失败')
  } finally {
    searchingTargets.value = false
  }
}

function selectTarget(t: any) {
  selectedTarget.value = t
  if (t.type === 'Series') {
    introForm.series_id = t.id
    introForm.item_id = ''
    if (t.season_num > 0) introForm.season_num = t.season_num
    loadSeasons(t.id)
  } else {
    introForm.item_id = t.id
    introForm.series_id = ''
    seasonOptions.value = []
    if (t.season_num > 0) introForm.season_num = t.season_num
  }
}


async function saveIntro() {
  const seriesId = introForm.series_id.trim()
  const itemId = introForm.item_id.trim()
  if (!itemId && !seriesId) {
    message.warning('请先搜索并选择剧集 / 单集，或直接填写 ID')
    return
  }
  if (introForm.intro_end_secs > 0 && introForm.intro_end_secs <= introForm.intro_start_secs) {
    message.warning('片头结束时间必须大于片头开始时间')
    return
  }
  savingMarker.value = true
  try {
    await upsertIntroMarker({
      series_id: seriesId,
      season_num: introForm.season_num,
      item_id: itemId,
      intro_start_secs: introForm.intro_start_secs,
      intro_end_secs: introForm.intro_end_secs,
      credits_start_secs: introForm.credits_start_secs,
    })
    showIntroModal.value = false
    message.success('跳过标记已保存')
    await Promise.all([reloadMarkers(0), loadMarkerSources()])
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    savingMarker.value = false
  }
}

async function deleteMarker(id: string) {
  const target = markers.value.find((m: any) => m.id === id)
  const ok = await confirmAction({
    title: '删除片头片尾标记',
    content: target?.title
      ? `将删除「${target.title}」的跳过标记，该集（或整季）将不再提供跳过按钮，可重新扫描生成。`
      : '删除后该集将不再提供跳过片头/片尾按钮，可重新扫描生成。',
    positiveText: '删除',
  })
  if (!ok) return
  try {
    await deleteIntroMarker(id)
    message.success('标记已删除')
    const nextOffset = markers.value.length === 1 && markerOffset.value > 0
      ? Math.max(0, markerOffset.value - markerPageSize)
      : markerOffset.value
    await Promise.all([reloadMarkers(nextOffset), loadMarkerSources()])
  } catch (e: any) {
    message.error(e.message || '删除失败')
  }
}

defineExpose({ load })
onMounted(load)
</script>
