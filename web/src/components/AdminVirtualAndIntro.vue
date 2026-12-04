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
        <n-button size="tiny" type="primary" @click="showIntroModal = true">+ 新增标记</n-button>
      </template>
      <div v-if="markers.length === 0" class="py-8 text-center text-sm text-ink-muted">
        暂无跳过标记（可按剧集 ID + 季号批量配置，或按单集 ID 精确配置）
      </div>
      <div v-else class="space-y-2.5 max-h-96 overflow-y-auto">
        <div
          v-for="m in markers"
          :key="m.id"
          class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3"
        >
          <div class="text-xs space-y-0.5 min-w-0">
            <div class="text-ink font-semibold truncate">
              {{ m.item_id ? `单集 ID: ${m.item_id}` : `剧集 ID: ${m.series_id} · 第 ${m.season_num} 季` }}
            </div>
            <div class="text-ink-muted">
              片头：{{ (m.intro_start_ticks / 1e7).toFixed(1) }}s → {{ (m.intro_end_ticks / 1e7).toFixed(1) }}s
              <span v-if="m.credits_start_ticks > 0"> · 片尾：{{ (m.credits_start_ticks / 1e7).toFixed(1) }}s</span>
            </div>
          </div>
          <n-button size="tiny" type="error" quaternary @click="deleteMarker(m.id)">删除</n-button>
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
          <n-button size="tiny" secondary :loading="submittingIntro" @click="triggerIntroSubmit">⬆ 共享最近标记</n-button>
          <n-button size="tiny" type="primary" :loading="savingIntroCfg" @click="saveIntroSkipCfg">保存引擎配置</n-button>
        </div>
      </template>

      <div class="grid grid-cols-1 lg:grid-cols-3 gap-4 text-xs">
        <!-- Online Providers -->
        <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
          <div class="text-sm font-semibold text-ink">在线片头库 (IntroDB / TheIntroDB)</div>
          <div class="flex items-center justify-between">
            <span>启用 IntroDB 查询与共享</span>
            <n-switch v-model:value="introCfg.enable_introdb" size="small" aria-label="启用 IntroDB 查询与共享" />
          </div>
          <n-input
            v-model:value="introCfg.introdb_base_url"
            size="small"
            aria-label="IntroDB 服务地址"
            placeholder="https://api.introdb.app"
          />
          <div class="space-y-1">
            <div class="flex items-center gap-1.5 text-ink-muted">
              <span>IntroDB API Key（只写不回显）</span>
              <n-tag v-if="introCfg.has_introdb_api_key" size="tiny" type="success">已保存</n-tag>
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
            <span>启用 TheIntroDB 查询与共享</span>
            <n-switch v-model:value="introCfg.enable_theintrodb" size="small" aria-label="启用 TheIntroDB 查询与共享" />
          </div>
          <n-input
            v-model:value="introCfg.theintrodb_base_url"
            size="small"
            aria-label="TheIntroDB 服务地址"
            placeholder="https://api.theintrodb.org/v4"
          />
          <div class="space-y-1">
            <div class="flex items-center gap-1.5 text-ink-muted">
              <span>TheIntroDB API Key（只写不回显）</span>
              <n-tag v-if="introCfg.has_theintrodb_api_key" size="tiny" type="success">已保存</n-tag>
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
      class="max-w-md max-h-[85vh] overflow-y-auto"
    >
      <n-form label-placement="top" size="small" @submit.prevent="saveIntro">
        <n-form-item label="剧集 ID（按整季生效，与单集 ID 二选一）">
          <n-input v-model:value="introForm.series_id" aria-label="剧集 ID" placeholder="可在剧集详情页 URL 获取" />
        </n-form-item>
        <n-form-item label="季号（按剧集生效时填写）">
          <n-input-number v-model:value="introForm.season_num" aria-label="季号" :min="0" :max="99" class="w-full" />
        </n-form-item>
        <n-form-item label="或指定单集 / 电影 ID（优先于整季规则）">
          <n-input v-model:value="introForm.item_id" aria-label="单集 / 电影 ID" placeholder="留空表示按剧集+季生效" />
        </n-form-item>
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
        <n-button type="primary" block attr-type="submit">保存跳过标记</n-button>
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
  apiFetch, getIntroSkipConfig, scanIntroSkip, submitIntroSkipMarkers, updateIntroSkipConfig,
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

async function load() {
  const [vl, mk, ic] = await Promise.all([
    apiFetch('/api/admin/virtual-libraries'),
    apiFetch('/api/admin/intro-markers'),
    getIntroSkipConfig().catch(() => null),
  ])
  vlibs.value = vl.items || []
  markers.value = mk.items || []
  if (ic) {
    Object.assign(introCfg, ic, { introdb_api_key: '', theintrodb_api_key: '' })
    if (!Array.isArray(introCfg.library_scope)) introCfg.library_scope = []
  }
}

async function saveIntroSkipCfg() {
  savingIntroCfg.value = true
  try {
    const saved = await updateIntroSkipConfig(introCfg)
    Object.assign(introCfg, saved, { introdb_api_key: '', theintrodb_api_key: '' })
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
  if (!introForm.item_id.trim() && !introForm.series_id.trim()) {
    message.warning('请填写剧集 ID 或单集 ID')
    return
  }
  try {
    await apiFetch('/api/admin/intro-markers', {
      method: 'PUT',
      body: JSON.stringify({
        series_id: introForm.series_id.trim(),
        season_num: introForm.season_num,
        item_id: introForm.item_id.trim(),
        intro_start_secs: introForm.intro_start_secs,
        intro_end_secs: introForm.intro_end_secs,
        credits_start_secs: introForm.credits_start_secs,
      }),
    })
    showIntroModal.value = false
    message.success('跳过标记已保存')
    await load()
  } catch (e: any) {
    message.error(e.message || '保存失败')
  }
}

async function deleteMarker(id: string) {
  const ok = await confirmAction({
    title: '删除片头片尾标记',
    content: '删除后该集将不再提供跳过片头/片尾按钮，可重新扫描生成。',
    positiveText: '删除',
  })
  if (!ok) return
  await apiFetch(`/api/admin/intro-markers/${id}`, { method: 'DELETE' })
  message.success('标记已删除')
  await load()
}

onMounted(load)
</script>
