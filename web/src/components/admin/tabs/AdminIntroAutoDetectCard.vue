<template>
  <section class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">片头 / 片尾自动检测、在线片头库与播放行为打标</h2>
        <p class="admin-section-desc">在线片头库查询、音频指纹与内嵌章节识别、播放快进行为自动打标</p>
      </div>
      <div class="admin-section-actions">
        <n-select
          v-model:value="scanLibraryId"
          size="tiny"
          clearable
          :disabled="!loaded || !!loadError"
          :options="libraryOptions"
          aria-label="扫描范围剧集库"
          placeholder="全部剧集库"
          style="width: 150px"
        />
        <n-button
          size="tiny"
          secondary
          :loading="scanningIntro"
          :disabled="!masterEnabled || !loaded || !!loadError"
          :title="!masterEnabled ? '请先启用 MediaInfoKeeper 插件' : (!loaded || loadError ? '配置尚未加载成功，暂不能执行' : undefined)"
          @click="triggerIntroScan"
        >
          扫描片头片尾
        </n-button>
        <n-button
          size="tiny"
          secondary
          :loading="submittingIntro"
          :disabled="!masterEnabled || !loaded || !!loadError || !canSubmitMarkers"
          :title="submitTitle"
          @click="triggerIntroSubmit"
        >
          <template #icon><IconUpload class="w-3.5 h-3.5" aria-hidden="true" /></template>
          共享最近标记
        </n-button>
        <n-button size="tiny" type="primary" :loading="savingIntroCfg" :disabled="!loaded || !!loadError" @click="saveIntroSkipCfg">保存引擎配置</n-button>
      </div>
    </div>

    <div v-if="loadError" class="mb-3 admin-well px-3 py-2 text-xs text-error flex items-center justify-between gap-3">
      <span>加载失败：{{ loadError }}</span>
      <n-button size="tiny" secondary @click="load">重试</n-button>
    </div>

    <div
      :inert="!loaded || !!loadError"
      :class="(!loaded || !!loadError) ? 'opacity-60 pointer-events-none select-none' : ''"
      class="grid grid-cols-1 lg:grid-cols-3 lg:divide-x lg:divide-[var(--border)] text-xs"
    >
      <!-- Online Providers -->
      <div class="pb-5 border-b border-[var(--border)] lg:border-b-0 lg:pb-0 lg:pr-6 space-y-2.5">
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
          <span class="text-ink-muted">共享回溯天数（0 = 不限天数）</span>
          <n-input-number
            v-model:value="introCfg.submit_window_days"
            size="small"
            aria-label="共享回溯天数"
            :min="0"
            :max="3650"
            style="width: 110px"
          />
        </div>
      </div>

      <!-- Audio Fingerprint & Chapters -->
      <div class="py-5 border-b border-[var(--border)] lg:border-y-0 lg:py-0 lg:px-6 space-y-2.5">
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
              :max="10"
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
      <div class="pt-5 lg:pt-0 lg:pl-6 space-y-2.5">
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
              :min="30"
              :max="120"
              class="w-full"
            />
          </div>
          <div>
            <div class="text-xs text-ink-muted mb-1">最大片头(s)</div>
            <n-input-number
              v-model:value="introCfg.max_intro_duration_seconds"
              size="small"
              aria-label="最大片头时长（秒）"
              :min="10"
              :max="600"
              class="w-full"
            />
          </div>
          <div>
            <div class="text-xs text-ink-muted mb-1">最大片尾(s)</div>
            <n-input-number
              v-model:value="introCfg.max_credits_duration_seconds"
              size="small"
              aria-label="最大片尾时长（秒）"
              :min="10"
              :max="600"
              class="w-full"
            />
          </div>
        </div>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { NButton, NInput, NInputNumber, NSelect, NSwitch, NTag, useMessage } from 'naive-ui'
import IconUpload from '~icons/lucide/upload'
import {
  apiFetch,
  getIntroSkipConfig,
  scanIntroSkip,
  submitIntroSkipMarkers,
  updateIntroSkipConfig,
} from '../../../api/client'

const props = withDefaults(defineProps<{ masterEnabled?: boolean }>(), { masterEnabled: true })

const message = useMessage()
const libraryOptions = ref<{ label: string; value: string }[]>([])
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const savingIntroCfg = ref(false)
const scanningIntro = ref(false)
const submittingIntro = ref(false)
const scanLibraryId = ref<string | null>(null)
const hasFFmpeg = ref(false)
const dirty = ref(false)
let responseSeq = 0
let applying = false
let editVersion = 0

const markerModeOptions = [
  { label: '仅当前集 (CurrentOnly)', value: 'CurrentOnly' },
  { label: '补齐同季缺失集 (FillMissing)', value: 'FillMissing' },
  { label: '覆盖同季非手动/非指纹集 (Overwrite)', value: 'Overwrite' },
]

const introCfg = reactive<any>({
  enable_introdb: true,
  introdb_base_url: 'https://api.introdb.app',
  has_introdb_api_key: false,
  introdb_api_key: '',
  enable_theintrodb: true,
  theintrodb_base_url: 'https://api.theintrodb.org/v4',
  has_theintrodb_api_key: false,
  theintrodb_api_key: '',
  scan_intro_on_favorite: true,
  filter_plain_chapters: true,
  intro_detection_fingerprint_minutes: 10,
  intro_detection_max_concurrent_count: 1,
  enable_intro_marker: false,
  intro_marker_mode: 'FillMissing',
  enable_credits_marker: false,
  credits_marker_mode: 'FillMissing',
  min_opening_plot_duration_seconds: 60,
  max_intro_duration_seconds: 180,
  max_credits_duration_seconds: 360,
  library_scope: [] as string[],
  submit_window_days: 3,
  submit_library_ids: [] as string[],
})

watch(
  introCfg,
  () => {
    if (!applying) {
      editVersion += 1
      dirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)

function applyIntroConfigResponse(res: any) {
  if (!res) return
  const cfg = res.config ?? res
  applying = true
  try {
    Object.assign(introCfg, cfg, { introdb_api_key: '', theintrodb_api_key: '' })
    if (!Array.isArray(introCfg.library_scope)) introCfg.library_scope = []
    if (!Array.isArray(introCfg.submit_library_ids)) introCfg.submit_library_ids = []
    if (typeof res.has_ffmpeg === 'boolean') hasFFmpeg.value = res.has_ffmpeg
  } finally {
    applying = false
  }
}

async function loadLibraries() {
  try {
    const res = await apiFetch('/api/admin/libraries')
    libraryOptions.value = (res.items || []).map((l: any) => ({ label: l.name, value: l.id }))
  } catch {
    libraryOptions.value = []
  }
}

async function load() {
  if (dirty.value) return
  const seq = ++responseSeq
  const versionAtStart = editVersion
  loading.value = true
  loaded.value = false
  loadError.value = ''
  void loadLibraries()
  try {
    const res = await getIntroSkipConfig()
    if (seq !== responseSeq) return
    if (!dirty.value && editVersion === versionAtStart) {
      applyIntroConfigResponse(res)
      dirty.value = false
    }
    loaded.value = true
  } catch (e: any) {
    if (seq !== responseSeq) return
    loadError.value = e?.message || '加载片头片尾自动检测配置失败'
    loaded.value = false
    message.error(loadError.value)
  } finally {
    if (seq === responseSeq) loading.value = false
  }
}

async function saveIntroSkipCfg() {
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  savingIntroCfg.value = true
  const versionAtSave = editVersion
  try {
    const saved = await updateIntroSkipConfig(introCfg)
    responseSeq += 1
    loading.value = false
    if (editVersion === versionAtSave) {
      applyIntroConfigResponse(saved)
      dirty.value = false
    }
    loaded.value = true
    loadError.value = ''
    message.success('片头片尾引擎配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存配置失败')
  } finally {
    savingIntroCfg.value = false
  }
}

function actionBlockedReason(): string {
  if (!props.masterEnabled) return '请先启用 MediaInfoKeeper 插件'
  if (!loaded.value || loadError.value) return '配置尚未加载成功，暂不能执行'
  return ''
}

async function triggerIntroScan() {
  const blocked = actionBlockedReason()
  if (blocked) {
    message.warning(blocked)
    return
  }
  scanningIntro.value = true
  try {
    const body = scanLibraryId.value ? { library_id: scanLibraryId.value } : { all_libraries: true }
    await scanIntroSkip(body)
    message.success('片头片尾扫描任务已加入后台队列')
  } catch (e: any) {
    message.error(e.message || '启动扫描失败')
  } finally {
    scanningIntro.value = false
  }
}

async function triggerIntroSubmit() {
  const blocked = actionBlockedReason()
  if (blocked) {
    message.warning(blocked)
    return
  }
  submittingIntro.value = true
  try {
    await submitIntroSkipMarkers({
      days: introCfg.submit_window_days ?? 0,
      library_ids: Array.isArray(introCfg.submit_library_ids) ? [...introCfg.submit_library_ids] : [],
    })
    message.success('片头片尾共享上报任务已加入后台队列')
  } catch (e: any) {
    message.error(e.message || '启动共享上报失败')
  } finally {
    submittingIntro.value = false
  }
}

const canSubmitMarkers = computed(
  () => Boolean(introCfg.has_introdb_api_key) || Boolean(introCfg.has_theintrodb_api_key),
)

const submitTitle = computed(() => {
  if (!props.masterEnabled) return '请先启用 MediaInfoKeeper 插件'
  if (!loaded.value || loadError.value) return '配置尚未加载成功，暂不能执行'
  return canSubmitMarkers.value
    ? '把最近标记共享到在线片头库'
    : '需先填写 IntroDB 或 TheIntroDB API Key 才能共享上报（查询不需要）'
})

defineExpose({ load })
</script>
