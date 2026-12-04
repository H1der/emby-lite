<template>
  <div class="space-y-6 mt-2 mx-auto w-full max-w-5xl">
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
    <!-- Virtual Libraries -->
    <n-card size="small" title="虚拟库 / 组合库">
      <template #header-extra>
        <n-button size="tiny" type="primary" @click="openCreateVLib">+ 新建虚拟库</n-button>
      </template>
      <div v-if="vlibs.length === 0" class="py-8 text-center text-sm text-ink-muted">
        暂无虚拟库（可按类型、评分、年份、多库组合动态聚合展示，并同步呈现在 Emby 客户端）
      </div>
      <div v-else class="space-y-3">
        <div
          v-for="vl in vlibs"
          :key="vl.id"
          class="rounded-2xl neu-inset p-3.5 flex flex-wrap items-center justify-between gap-2"
        >
          <div class="min-w-0">
            <div class="font-semibold text-ink">
              {{ vl.name }}
              <n-tag size="tiny" :type="vl.enabled ? 'success' : 'default'" class="ml-1.5">
                {{ vl.enabled ? '启用' : '停用' }}
              </n-tag>
            </div>
            <div class="text-xs text-ink-muted mt-0.5 truncate">
              类型：{{ (vl.rule?.genres || []).join('/') || '不限' }} ·
              最低评分：{{ vl.rule?.min_rating || '不限' }} ·
              年份：{{ vl.rule?.min_year || '*' }}–{{ vl.rule?.max_year || '*' }}
            </div>
          </div>
          <div class="flex items-center gap-1.5">
            <n-button size="tiny" secondary @click="generateCover(vl.id)">拼贴封面</n-button>
            <n-button size="tiny" secondary @click="openEditVLib(vl)">编辑</n-button>
            <n-button size="tiny" type="error" quaternary @click="deleteVLib(vl.id)">删除</n-button>
          </div>
        </div>
      </div>
    </n-card>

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
    </div>

    <!-- Phase 2: Full Intro/Credits Auto-Detection, Online Providers & Playback Marking Engine -->
    <n-card size="small" title="片头 / 片尾自动检测、在线片头库与播放行为打标">
      <template #header-extra>
        <div class="flex flex-wrap items-center gap-2">
          <n-select
            v-model:value="scanLibraryId"
            size="tiny"
            clearable
            :options="libraryOptions"
            aria-label="扫描范围剧集库"
            placeholder="全部剧集库"
            style="width: 150px"
          />
          <n-button size="tiny" secondary :loading="scanningIntro" @click="triggerIntroScan">扫描片头片尾</n-button>
          <n-button
            size="tiny"
            secondary
            :loading="submittingIntro"
            :disabled="!canSubmitMarkers"
            :title="canSubmitMarkers ? '把最近标记共享到在线片头库' : '需先填写 IntroDB 或 TheIntroDB API Key 才能共享上报（查询不需要）'"
            @click="triggerIntroSubmit"
          >⬆ 共享最近标记</n-button>
          <n-button size="tiny" type="primary" :loading="savingIntroCfg" @click="saveIntroSkipCfg">保存引擎配置</n-button>
        </div>
      </template>

      <div class="grid grid-cols-1 lg:grid-cols-3 gap-4 text-xs">
        <!-- Online Providers -->
        <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
          <div class="text-sm font-semibold text-ink">在线片头库 (IntroDB / TheIntroDB)</div>
          <div class="text-xs text-ink-muted leading-relaxed">
            两家均支持<strong class="text-ink">匿名查询</strong>，API Key 只用于「共享上报」提交，留空也能正常查询。
          </div>
          <div class="flex items-center justify-between">
            <span>启用 IntroDB 查询</span>
            <n-switch v-model:value="introCfg.enable_introdb" size="small" aria-label="启用 IntroDB 查询" />
          </div>
          <n-input
            v-model:value="introCfg.introdb_base_url"
            size="small"
            aria-label="IntroDB 服务地址"
            placeholder="https://api.introdb.app"
          />
          <div class="space-y-1">
            <div class="flex items-center gap-1.5 text-ink-muted">
              <span>IntroDB API Key（仅提交需要，留空只查询）</span>
              <n-tag v-if="introCfg.has_introdb_api_key" size="tiny" type="success">已保存</n-tag>
              <n-tag v-else size="tiny" :bordered="false">未设置</n-tag>
            </div>
            <n-input
              v-model:value="introCfg.introdb_api_key"
              size="small"
              type="password"
              aria-label="IntroDB API Key"
              show-password-on="click"
              placeholder="留空保持不变"
            />
          </div>
          <div class="flex items-center justify-between pt-2 border-t border-[var(--border)]">
            <span>启用 TheIntroDB 查询</span>
            <n-switch v-model:value="introCfg.enable_theintrodb" size="small" aria-label="启用 TheIntroDB 查询" />
          </div>
          <n-input
            v-model:value="introCfg.theintrodb_base_url"
            size="small"
            aria-label="TheIntroDB 服务地址"
            placeholder="https://api.theintrodb.org/v4"
          />
          <div class="space-y-1">
            <div class="flex items-center gap-1.5 text-ink-muted">
              <span>TheIntroDB API Key（可选，仅提交需要）</span>
              <n-tag v-if="introCfg.has_theintrodb_api_key" size="tiny" type="success">已保存</n-tag>
              <n-tag v-else size="tiny" :bordered="false">未设置</n-tag>
            </div>
            <n-input
              v-model:value="introCfg.theintrodb_api_key"
              size="small"
              type="password"
              aria-label="TheIntroDB API Key"
              show-password-on="click"
              placeholder="留空保持不变"
            />
          </div>
          <div class="flex items-center justify-between pt-1">
            <span class="text-ink-muted">共享回溯天数</span>
            <n-input-number
              v-model:value="introCfg.submit_window_days"
              size="small"
              aria-label="共享回溯天数"
              :min="1"
              :max="90"
              style="width: 110px"
            />
          </div>
        </div>

        <!-- Audio Fingerprint & Chapters -->
        <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
          <div class="text-sm font-semibold text-ink">音频指纹与内嵌章节识别</div>
          <div class="flex items-center justify-between">
            <span>过滤普通章节 (Chapter 01/02)</span>
            <n-switch v-model:value="introCfg.filter_plain_chapters" size="small" aria-label="过滤普通章节" />
          </div>
          <div class="flex items-center justify-between">
            <span>收藏剧集 / 新集入库自动扫描片头</span>
            <n-switch v-model:value="introCfg.scan_intro_on_favorite" size="small" aria-label="收藏剧集 / 新集入库自动扫描片头" />
          </div>
          <div class="grid grid-cols-2 gap-2 pt-1">
            <div>
              <div class="text-ink-muted mb-1">片头指纹窗口(分)</div>
              <n-input-number
                v-model:value="introCfg.intro_detection_fingerprint_minutes"
                size="small"
                aria-label="片头指纹窗口（分钟）"
                :min="2"
                :max="20"
                class="w-full"
              />
            </div>
            <div>
              <div class="text-ink-muted mb-1">FFmpeg 指纹并发</div>
              <n-input-number
                v-model:value="introCfg.intro_detection_max_concurrent_count"
                size="small"
                aria-label="FFmpeg 指纹并发"
                :min="1"
                :max="8"
                class="w-full"
              />
            </div>
          </div>
          <div class="pt-1">
            <div class="text-ink-muted mb-1">限定生效媒体库（留空为全部）</div>
            <n-select
              v-model:value="introCfg.library_scope"
              size="small"
              multiple
              clearable
              aria-label="限定生效媒体库"
              :options="libraryOptions"
            />
          </div>
          <div class="text-xs text-ink-muted leading-relaxed">
            优先级：手动标记 &gt; 同季音频指纹 &gt; 内嵌章节 OP/ED 关键字 &gt; TheIntroDB / IntroDB &gt; 播放快进行为打标。
          </div>
        </div>

        <!-- Playback Behavior Auto-Marker -->
        <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
          <div class="text-sm font-semibold text-ink">播放快进行为自动打标</div>
          <div class="flex items-center justify-between">
            <span>启用片头快进自动打标</span>
            <n-switch v-model:value="introCfg.enable_intro_marker" size="small" aria-label="启用片头快进自动打标" />
          </div>
          <div>
            <div class="text-ink-muted mb-1">片头同季传播模式</div>
            <n-select
              v-model:value="introCfg.intro_marker_mode"
              size="small"
              aria-label="片头同季传播模式"
              :options="markerModeOptions"
            />
          </div>
          <div class="flex items-center justify-between pt-1">
            <span>启用片尾跳过自动打标</span>
            <n-switch v-model:value="introCfg.enable_credits_marker" size="small" aria-label="启用片尾跳过自动打标" />
          </div>
          <div>
            <div class="text-ink-muted mb-1">片尾同季传播模式</div>
            <n-select
              v-model:value="introCfg.credits_marker_mode"
              size="small"
              aria-label="片尾同季传播模式"
              :options="markerModeOptions"
            />
          </div>
          <div class="grid grid-cols-3 gap-2 pt-1">
            <div>
              <div class="text-xs text-ink-muted mb-1">开场剧情(s)</div>
              <n-input-number
                v-model:value="introCfg.min_opening_plot_duration_seconds"
                size="small"
                aria-label="开场剧情时长（秒）"
                :min="0"
                :max="600"
                class="w-full"
              />
            </div>
            <div>
              <div class="text-xs text-ink-muted mb-1">最大片头(s)</div>
              <n-input-number
                v-model:value="introCfg.max_intro_duration_seconds"
                size="small"
                aria-label="最大片头时长（秒）"
                :min="30"
                :max="900"
                class="w-full"
              />
            </div>
            <div>
              <div class="text-xs text-ink-muted mb-1">最大片尾(s)</div>
              <n-input-number
                v-model:value="introCfg.max_credits_duration_seconds"
                size="small"
                aria-label="最大片尾时长（秒）"
                :min="30"
                :max="900"
                class="w-full"
              />
            </div>
          </div>
        </div>
      </div>
    </n-card>

    <!-- Virtual Library Modal -->
    <n-modal
      v-model:show="showVLibModal"
      preset="card"
      :title="editingVLibId ? '编辑虚拟库' : '新建虚拟库'"
      class="max-w-lg max-h-[85vh] overflow-y-auto"
    >
      <n-form label-placement="top" size="small" @submit.prevent="saveVLib">
        <n-form-item label="虚拟库名称">
          <n-input v-model:value="vlibForm.name" aria-label="虚拟库名称" placeholder="例如：高分科幻 / 豆瓣精选" />
        </n-form-item>
        <n-form-item label="来源物理库（不选表示全部可见库）">
          <n-select v-model:value="vlibForm.library_ids" multiple aria-label="来源物理库" :options="libraryOptions" />
        </n-form-item>
        <div class="grid grid-cols-2 gap-3">
          <n-form-item label="条目类型">
            <n-select v-model:value="vlibForm.item_types" multiple aria-label="条目类型" :options="typeOptions" />
          </n-form-item>
          <n-form-item label="类型筛选（逗号分隔）">
            <n-input v-model:value="vlibForm.genresText" aria-label="类型筛选（逗号分隔）" placeholder="科幻, 悬疑" />
          </n-form-item>
          <n-form-item label="最低评分">
            <n-input-number
              v-model:value="vlibForm.min_rating"
              aria-label="最低评分"
              :min="0"
              :max="10"
              :step="0.5"
              class="w-full"
            />
          </n-form-item>
          <n-form-item label="默认排序">
            <n-select v-model:value="vlibForm.sort_by" aria-label="默认排序" :options="sortOptions" />
          </n-form-item>
          <n-form-item label="起始年份">
            <n-input-number v-model:value="vlibForm.min_year" aria-label="起始年份" :min="0" :max="2100" class="w-full" />
          </n-form-item>
          <n-form-item label="截止年份">
            <n-input-number v-model:value="vlibForm.max_year" aria-label="截止年份" :min="0" :max="2100" class="w-full" />
          </n-form-item>
        </div>
        <n-form-item>
          <n-checkbox v-model:checked="vlibForm.enabled">在首页与 Emby 客户端中启用</n-checkbox>
        </n-form-item>
        <n-button type="primary" block attr-type="submit">保存虚拟库</n-button>
      </n-form>
    </n-modal>

    <!-- Intro Marker Modal -->
    <n-modal
      v-model:show="showIntroModal"
      preset="card"
      title="新增片头 / 片尾跳过标记"
      class="max-w-lg max-h-[85vh] overflow-y-auto"
    >
      <n-form label-placement="top" size="small" @submit.prevent="saveIntro">
        <!-- Pick the target by name; the ID is derived, never typed. -->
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
  NButton, NCard, NCheckbox, NForm, NFormItem, NInput, NInputNumber, NModal, NSelect, NSwitch, NTag, useMessage,
} from 'naive-ui'
import {
  apiFetch,
  deleteIntroMarker,
  getIntroMarkerSeasons,
  getIntroMarkerSources,
  getIntroSkipConfig,
  listIntroMarkers,
  scanIntroSkip,
  searchIntroMarkerTargets,
  submitIntroSkipMarkers,
  updateIntroSkipConfig,
  upsertIntroMarker,
} from '../api/client'
import { useConfirm } from '../composables/useConfirm'

const props = defineProps<{ libraries: any[] }>()
const message = useMessage()
const { confirmAction } = useConfirm()

const vlibs = ref<any[]>([])
const markers = ref<any[]>([])

const showVLibModal = ref(false)
const editingVLibId = ref('')
const vlibForm = reactive({
  name: '',
  library_ids: [] as string[],
  item_types: [] as string[],
  genresText: '',
  min_rating: 0,
  min_year: 0,
  max_year: 0,
  sort_by: 'DateCreated',
  enabled: true,
})

const showIntroModal = ref(false)
const introForm = reactive({
  series_id: '',
  season_num: 1,
  item_id: '',
  intro_start_secs: 0,
  intro_end_secs: 90,
  credits_start_secs: 0,
})

// --- Marker list: server-side search/filter/pagination -------------------
// A marker row carries the resolved series/episode names, so the list shows
// "斗罗大陆 · S01E05 觉醒" instead of a bare 32-char item ID.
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

/** The raw ID kept as a secondary hint, since advanced users still need it. */
function markerIdHint(m: any): string {
  if (m.scope === 'season') return `剧集 ${m.series_id || '—'}`
  return `条目 ${m.item_id || '—'}`
}

// --- Add-marker target picker -------------------------------------------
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
    // Fall back to what the raw IDs imply when the operator typed IDs manually.
    if (introForm.item_id.trim()) return 'episode'
    return 'season'
  }
  return t.type === 'Series' ? 'season' : t.type === 'Movie' ? 'movie' : 'episode'
})

// Seasons that really exist for the selected series, so the operator picks a
// real season number instead of guessing.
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
    // Default to the first real season when the current pick is not present.
    if (seasonOptions.value.length > 0 && !seasonOptions.value.some((o) => o.value === introForm.season_num)) {
      introForm.season_num = seasonOptions.value[0].value
    }
  } catch {
    seasonOptions.value = []
  }
}

const libraryOptions = computed(() => props.libraries.map((l) => ({ label: l.name, value: l.id })))
const typeOptions = [
  { label: '电影 (Movie)', value: 'Movie' },
  { label: '剧集 (Series)', value: 'Series' },
]
const sortOptions = [
  { label: '最近添加', value: 'DateCreated' },
  { label: '评分最高', value: 'CommunityRating' },
  { label: '按年份', value: 'ProductionYear' },
  { label: '按名称', value: 'SortName' },
]
const markerModeOptions = [
  { label: '仅当前集 (CurrentOnly)', value: 'CurrentOnly' },
  { label: '补齐同季缺失集 (FillMissing)', value: 'FillMissing' },
  { label: '覆盖同季非手动/非指纹集 (Overwrite)', value: 'Overwrite' },
]

const savingIntroCfg = ref(false)
const scanningIntro = ref(false)
const submittingIntro = ref(false)
const scanLibraryId = ref<string | null>(null)
const hasFFmpeg = ref(false)
const introCfg = reactive<any>({
  enable_introdb: false,
  introdb_base_url: 'https://api.introdb.app',
  has_introdb_api_key: false,
  introdb_api_key: '',
  enable_theintrodb: false,
  theintrodb_base_url: 'https://api.theintrodb.org/v4',
  has_theintrodb_api_key: false,
  theintrodb_api_key: '',
  scan_intro_on_favorite: false,
  filter_plain_chapters: true,
  intro_detection_fingerprint_minutes: 10,
  intro_detection_max_concurrent_count: 2,
  enable_intro_marker: false,
  intro_marker_mode: 'FillMissing',
  enable_credits_marker: false,
  credits_marker_mode: 'FillMissing',
  min_opening_plot_duration_seconds: 15,
  max_intro_duration_seconds: 300,
  max_credits_duration_seconds: 300,
  library_scope: [] as string[],
  submit_window_days: 7,
})

/**
 * The introskip config endpoint wraps its payload as `{ config, has_ffmpeg }`.
 * Copying that envelope straight into the form would leave every real field
 * untouched (so switches snapped back to off and typed keys vanished on save),
 * which is why the config is unwrapped here in one place.
 */
function applyIntroConfigResponse(res: any) {
  if (!res) return
  const cfg = res.config ?? res
  Object.assign(introCfg, cfg, { introdb_api_key: '', theintrodb_api_key: '' })
  if (!Array.isArray(introCfg.library_scope)) introCfg.library_scope = []
  if (!Array.isArray(introCfg.submit_library_ids)) introCfg.submit_library_ids = []
  if (typeof res.has_ffmpeg === 'boolean') hasFFmpeg.value = res.has_ffmpeg
}

async function load() {
  const [vl, ic] = await Promise.all([
    apiFetch('/api/admin/virtual-libraries'),
    getIntroSkipConfig().catch(() => null),
  ])
  vlibs.value = vl.items || []
  applyIntroConfigResponse(ic)
  await Promise.all([reloadMarkers(0), loadMarkerSources()])
}

/** Reloads one page of markers with the current search/filter state. */
async function reloadMarkers(offset = markerOffset.value) {
  loadingMarkers.value = true
  try {
    const res = await listIntroMarkers({
      q: markerFilters.q,
      scope: markerFilters.scope,
      source: markerFilters.source,
      library_id: markerFilters.library_id || 'all',      offset,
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
    // The source filter is optional; keep the default "all" option on failure.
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

// --- Add-marker target picker -------------------------------------------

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
    // Season-scope rule: the marker applies to every episode of that season.
    introForm.series_id = t.id
    introForm.item_id = ''
    if (t.season_num > 0) introForm.season_num = t.season_num
    loadSeasons(t.id)
  } else {
    // Episode/movie rule: item-level markers win over season rules.
    introForm.item_id = t.id
    introForm.series_id = ''
    seasonOptions.value = []
    if (t.season_num > 0) introForm.season_num = t.season_num
  }
}

async function saveIntroSkipCfg() {
  savingIntroCfg.value = true
  try {
    const saved = await updateIntroSkipConfig(introCfg)
    // Re-apply from the saved payload so the form reflects what the server
    // actually stored (clamped numbers, normalized URLs, new has_*_api_key).
    applyIntroConfigResponse(saved)
    message.success('片头片尾引擎配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存配置失败')
  } finally {
    savingIntroCfg.value = false
  }
}

async function triggerIntroScan() {
  scanningIntro.value = true
  try {
    const body = scanLibraryId.value ? { library_id: scanLibraryId.value } : {}
    await scanIntroSkip(body)
    message.success('片头片尾扫描任务已加入后台队列')
  } catch (e: any) {
    message.error(e.message || '启动扫描失败')
  } finally {
    scanningIntro.value = false
  }
}

async function triggerIntroSubmit() {
  submittingIntro.value = true
  try {
    await submitIntroSkipMarkers({ days: introCfg.submit_window_days || 7 })
    message.success('片头片尾共享上报任务已加入后台队列')
  } catch (e: any) {
    message.error(e.message || '启动共享上报失败')
  } finally {
    submittingIntro.value = false
  }
}

// Sharing needs a key on at least one provider; lookups never do.
const canSubmitMarkers = computed(
  () => Boolean(introCfg.has_introdb_api_key) || Boolean(introCfg.has_theintrodb_api_key),
)

function openCreateVLib() {
  editingVLibId.value = ''
  vlibForm.name = ''
  vlibForm.library_ids = []
  vlibForm.item_types = []
  vlibForm.genresText = ''
  vlibForm.min_rating = 0
  vlibForm.min_year = 0
  vlibForm.max_year = 0
  vlibForm.sort_by = 'DateCreated'
  vlibForm.enabled = true
  showVLibModal.value = true
}

function openEditVLib(vl: any) {
  editingVLibId.value = vl.id
  vlibForm.name = vl.name || ''
  vlibForm.library_ids = [...(vl.rule?.library_ids || [])]
  vlibForm.item_types = [...(vl.rule?.item_types || [])]
  vlibForm.genresText = (vl.rule?.genres || []).join(', ')
  vlibForm.min_rating = vl.rule?.min_rating || 0
  vlibForm.min_year = vl.rule?.min_year || 0
  vlibForm.max_year = vl.rule?.max_year || 0
  vlibForm.sort_by = vl.rule?.sort_by || 'DateCreated'
  vlibForm.enabled = Boolean(vl.enabled)
  showVLibModal.value = true
}

async function saveVLib() {
  if (!vlibForm.name.trim()) {
    message.warning('请输入虚拟库名称')
    return
  }
  const genres = vlibForm.genresText.split(/[,，]/).map((s) => s.trim()).filter(Boolean)
  const payload = {
    name: vlibForm.name.trim(),
    enabled: vlibForm.enabled,
    rule: {
      library_ids: vlibForm.library_ids,
      item_types: vlibForm.item_types,
      genres,
      min_rating: vlibForm.min_rating || 0,
      min_year: vlibForm.min_year || 0,
      max_year: vlibForm.max_year || 0,
      sort_by: vlibForm.sort_by,
    },
  }
  if (editingVLibId.value) {
    await apiFetch(`/api/admin/virtual-libraries/${editingVLibId.value}`, { method: 'PUT', body: JSON.stringify(payload) })
    message.success('虚拟库已更新')
  } else {
    await apiFetch('/api/admin/virtual-libraries', { method: 'POST', body: JSON.stringify(payload) })
    message.success('虚拟库已创建')
  }
  showVLibModal.value = false
  await load()
}

async function deleteVLib(id: string) {
  const vl = vlibs.value.find((x: any) => x.id === id)
  const ok = await confirmAction({
    title: '删除虚拟库',
    content: `将删除虚拟库「${vl?.name || id}」。仅移除聚合视图，源媒体库与文件不受影响。`,
    positiveText: '删除',
  })
  if (!ok) return
  await apiFetch(`/api/admin/virtual-libraries/${id}`, { method: 'DELETE' })
  message.success('虚拟库已删除')
  await load()
}

async function generateCover(id: string) {
  const res = await apiFetch(`/api/admin/libraries/${id}/cover/generate`, { method: 'POST' })
  message.success(`拼贴封面已生成（使用了 ${res.poster_count ?? 0} 张海报）`)
  await load()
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
    // Stay on the current page unless it just became empty.
    const nextOffset = markers.value.length === 1 && markerOffset.value > 0
      ? Math.max(0, markerOffset.value - markerPageSize)
      : markerOffset.value
    await Promise.all([reloadMarkers(nextOffset), loadMarkerSources()])
  } catch (e: any) {
    message.error(e.message || '删除失败')
  }
}

onMounted(load)
</script>
