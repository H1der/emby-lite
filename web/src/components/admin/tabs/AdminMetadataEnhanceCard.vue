<template>
  <div class="grid grid-cols-1 lg:grid-cols-2 lg:divide-x lg:divide-[var(--border)]">
    <section class="pb-6 border-b border-[var(--border)] lg:border-b-0 lg:pb-0 lg:pr-8">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">TMDB 中文回退、剧集组与豆瓣角色名增强</h2>
          <p class="admin-section-desc">备选语言回退链、原语言海报、剧集组与豆瓣中文角色名</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" type="primary" :loading="savingScraperEnh" :disabled="!scraperLoaded || !!scraperLoadError" @click="saveScraperEnhance">保存增强配置</n-button>
        </div>
      </div>
      <div v-if="scraperLoadError" class="mb-3 admin-well px-3 py-2 text-xs text-error flex items-center justify-between gap-3">
        <span>加载失败：{{ scraperLoadError }}</span>
        <n-button size="tiny" secondary :loading="scraperLoading" @click="loadScraperEnhance">重试</n-button>
      </div>
      <div
        :inert="!scraperLoaded || !!scraperLoadError"
        :class="(!scraperLoaded || !!scraperLoadError) ? 'opacity-60 pointer-events-none select-none' : ''"
      >
        <n-form label-placement="top" size="small">
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 mb-3">
          <n-checkbox v-model:checked="scraperEnh.enable_alternative_title_fallback">启用中文备选语言回退链</n-checkbox>
          <n-checkbox v-model:checked="scraperEnh.block_non_fallback_language">屏蔽非备选语言（英文）简介</n-checkbox>
          <n-checkbox v-model:checked="scraperEnh.enable_original_poster">优先使用原语言海报</n-checkbox>
          <n-checkbox v-model:checked="scraperEnh.enable_moviedb_episode_group">支持 TMDB 剧集组 (TmdbEg)</n-checkbox>
          <n-checkbox v-model:checked="scraperEnh.enable_local_episode_group">读取本地 episodegroup.json</n-checkbox>
          <n-checkbox v-model:checked="scraperEnh.enable_missing_episodes_enhance">启用缺失剧集查询增强</n-checkbox>
          <n-checkbox v-model:checked="scraperEnh.enable_douban_role">全局启用豆瓣中文角色名补全</n-checkbox>
        </div>
        <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
          <n-form-item label="备选语言回退顺序" class="sm:col-span-2">
            <n-select
              v-model:value="scraperEnh.fallback_languages"
              multiple
              :options="fallbackLangOptions"
              placeholder="zh-SG, zh-HK, zh-TW"
            />
          </n-form-item>
          <n-form-item label="刮削并发数">
            <n-input-number v-model:value="scraperEnh.max_concurrent_count" :min="1" :max="20" class="w-full" />
          </n-form-item>
        </div>
        </n-form>
      </div>
    </section>

    <section class="pt-6 lg:pt-0 lg:pl-8">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">刷新最近入库元数据</h2>
          <p class="admin-section-desc">补全刚开播/缺中文条目</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" secondary :loading="savingRecentRefresh" :disabled="!recentLoaded || !!recentLoadError" @click="saveRecentRefresh">保存配置</n-button>
          <n-button
            size="tiny"
            type="primary"
            :loading="runningRecentRefresh"
            :disabled="!masterEnabled || !recentLoaded || !!recentLoadError"
            :title="!masterEnabled ? '请先启用 MediaInfoKeeper 插件' : (!recentLoaded || recentLoadError ? '配置尚未加载成功，暂不能执行' : undefined)"
            @click="triggerRecentRefresh"
          >
            <template #icon><IconZap class="w-3.5 h-3.5" aria-hidden="true" /></template>
            立即执行
          </n-button>
        </div>
      </div>
      <div v-if="recentLoadError" class="mb-3 admin-well px-3 py-2 text-xs text-error flex items-center justify-between gap-3">
        <span>加载失败：{{ recentLoadError }}</span>
        <n-button size="tiny" secondary :loading="recentLoading" @click="loadRecentRefresh">重试</n-button>
      </div>
      <div
        :inert="!recentLoaded || !!recentLoadError"
        :class="(!recentLoaded || !!recentLoadError) ? 'opacity-60 pointer-events-none select-none' : ''"
      >
        <n-form label-placement="top" size="small">
        <div class="grid grid-cols-2 gap-3">
          <n-form-item label="回溯入库天数">
            <n-input-number v-model:value="recentRefresh.days" :min="1" :max="365" class="w-full" />
          </n-form-item>
          <n-form-item label="刷新模式">
            <n-select v-model:value="recentRefresh.mode" :options="refreshModeOptions" />
          </n-form-item>
        </div>
        <n-form-item label="限定媒体库（留空为全部）">
          <n-select v-model:value="recentRefresh.library_ids" multiple clearable :options="libraryOptions" placeholder="全部媒体库" />
        </n-form-item>
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-2">
          <n-checkbox v-model:checked="recentRefresh.enable_premiere_date_filter">仅刷新近期首播条目</n-checkbox>
          <n-checkbox v-model:checked="recentRefresh.refresh_completed_series_episodes">已完结剧集连同刷新全集</n-checkbox>
          <n-checkbox v-model:checked="recentRefresh.replace_existing_images">替换已有海报/背景图</n-checkbox>
          <n-checkbox v-model:checked="recentRefresh.replace_existing_thumbnails">替换已有单集缩略图</n-checkbox>
        </div>
        </n-form>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { NButton, NCheckbox, NForm, NFormItem, NInputNumber, NSelect, useMessage } from 'naive-ui'
import IconZap from '~icons/lucide/zap'
import {
  apiFetch,
  getRecentRefreshConfig,
  getScraperEnhanceConfig,
  runRecentMetadataRefresh,
  updateRecentRefreshConfig,
  updateScraperEnhanceConfig,
} from '../../../api/client'

const props = withDefaults(defineProps<{ masterEnabled?: boolean }>(), { masterEnabled: true })
const message = useMessage()

const scraperLoading = ref(false)
const scraperLoaded = ref(false)
const scraperLoadError = ref('')
const scraperDirty = ref(false)
const savingScraperEnh = ref(false)
let scraperSeq = 0
let scraperApplying = false
let scraperEditVersion = 0

const recentLoading = ref(false)
const recentLoaded = ref(false)
const recentLoadError = ref('')
const recentDirty = ref(false)
const savingRecentRefresh = ref(false)
const runningRecentRefresh = ref(false)
let recentSeq = 0
let recentApplying = false
let recentEditVersion = 0

const libraryOptions = ref<{ label: string; value: string }[]>([])

const fallbackLangOptions = [
  { label: 'zh-CN (简体中文)', value: 'zh-CN' },
  { label: 'zh-SG (新加坡中文)', value: 'zh-SG' },
  { label: 'zh-HK (香港繁体)', value: 'zh-HK' },
  { label: 'zh-TW (台湾繁体)', value: 'zh-TW' },
]
const refreshModeOptions = [
  { label: '仅补缺 (Fill)', value: 'Fill' },
  { label: '覆盖刷新 (Replace)', value: 'Replace' },
]

const scraperEnh = reactive<any>({
  max_concurrent_count: 3,
  enable_alternative_title_fallback: true,
  fallback_languages: ['zh-SG', 'zh-HK', 'zh-TW'] as string[],
  block_non_fallback_language: false,
  enable_original_poster: false,
  enable_moviedb_episode_group: true,
  enable_missing_episodes_enhance: true,
  enable_local_episode_group: false,
  enable_douban_role: false,
})

const recentRefresh = reactive<any>({
  days: 3,
  mode: 'Fill',
  replace_existing_images: false,
  replace_existing_thumbnails: false,
  enable_premiere_date_filter: false,
  refresh_completed_series_episodes: false,
  library_ids: [] as string[],
})

watch(
  scraperEnh,
  () => {
    if (!scraperApplying) {
      scraperEditVersion += 1
      scraperDirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)
watch(
  recentRefresh,
  () => {
    if (!recentApplying) {
      recentEditVersion += 1
      recentDirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)

function applyScraperEnh(src: any) {
  scraperApplying = true
  try {
    Object.assign(scraperEnh, src)
    if (!Array.isArray(scraperEnh.fallback_languages)) scraperEnh.fallback_languages = ['zh-SG', 'zh-HK', 'zh-TW']
  } finally {
    scraperApplying = false
  }
}

function applyRecentRefresh(src: any) {
  recentApplying = true
  try {
    Object.assign(recentRefresh, src)
    if (!Array.isArray(recentRefresh.library_ids)) recentRefresh.library_ids = []
  } finally {
    recentApplying = false
  }
}

async function loadLibraries() {
  try {
    const libs = await apiFetch('/api/admin/libraries')
    if (libs?.items) {
      libraryOptions.value = libs.items.map((l: any) => ({ label: l.name, value: l.id }))
    }
  } catch {
    libraryOptions.value = []
  }
}

async function loadScraperEnhance() {
  if (scraperDirty.value) return
  const seq = ++scraperSeq
  const versionAtStart = scraperEditVersion
  scraperLoading.value = true
  scraperLoaded.value = false
  scraperLoadError.value = ''
  try {
    const enh = await getScraperEnhanceConfig()
    if (seq !== scraperSeq) return
    if (!scraperDirty.value && scraperEditVersion === versionAtStart) {
      applyScraperEnh(enh)
      scraperDirty.value = false
    }
    scraperLoaded.value = true
  } catch (e: any) {
    if (seq !== scraperSeq) return
    scraperLoadError.value = e?.message || '加载刮削增强配置失败'
    scraperLoaded.value = false
    message.error(scraperLoadError.value)
  } finally {
    if (seq === scraperSeq) scraperLoading.value = false
  }
}

async function loadRecentRefresh() {
  if (recentDirty.value) return
  const seq = ++recentSeq
  const versionAtStart = recentEditVersion
  recentLoading.value = true
  recentLoaded.value = false
  recentLoadError.value = ''
  try {
    const rr = await getRecentRefreshConfig()
    if (seq !== recentSeq) return
    if (!recentDirty.value && recentEditVersion === versionAtStart) {
      applyRecentRefresh(rr)
      recentDirty.value = false
    }
    recentLoaded.value = true
  } catch (e: any) {
    if (seq !== recentSeq) return
    recentLoadError.value = e?.message || '加载最近入库刷新配置失败'
    recentLoaded.value = false
    message.error(recentLoadError.value)
  } finally {
    if (seq === recentSeq) recentLoading.value = false
  }
}

async function load() {
  await Promise.all([loadScraperEnhance(), loadRecentRefresh(), loadLibraries()])
}

async function saveScraperEnhance() {
  if (!scraperLoaded.value || scraperLoadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  savingScraperEnh.value = true
  const versionAtSave = scraperEditVersion
  try {
    const saved = await updateScraperEnhanceConfig(scraperEnh)
    scraperSeq += 1
    scraperLoading.value = false
    if (scraperEditVersion === versionAtSave) {
      applyScraperEnh(saved)
      scraperDirty.value = false
    }
    scraperLoaded.value = true
    scraperLoadError.value = ''
    message.success('TMDB 增强与豆瓣配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存增强配置失败')
  } finally {
    savingScraperEnh.value = false
  }
}

async function saveRecentRefresh() {
  if (!recentLoaded.value || recentLoadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  savingRecentRefresh.value = true
  const versionAtSave = recentEditVersion
  try {
    const saved = await updateRecentRefreshConfig(recentRefresh)
    recentSeq += 1
    recentLoading.value = false
    if (recentEditVersion === versionAtSave) {
      applyRecentRefresh(saved)
      recentDirty.value = false
    }
    recentLoaded.value = true
    recentLoadError.value = ''
    message.success('最近入库刷新配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存配置失败')
  } finally {
    savingRecentRefresh.value = false
  }
}

async function triggerRecentRefresh() {
  if (!props.masterEnabled) {
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
  if (!recentLoaded.value || recentLoadError.value) {
    message.warning('配置尚未加载成功，暂不能执行')
    return
  }
  runningRecentRefresh.value = true
  try {
    await runRecentMetadataRefresh(recentRefresh)
    message.success('刷新最近入库元数据任务已提交到后台队列')
  } catch (e: any) {
    message.error(e.message || '触发刷新失败')
  } finally {
    runningRecentRefresh.value = false
  }
}

defineExpose({ load })
</script>
