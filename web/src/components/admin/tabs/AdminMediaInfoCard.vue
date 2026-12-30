<template>
  <section class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">MediaInfo 持久化、预加载与蓝光探测</h2>
        <p class="admin-section-desc">异步提取并发、播放预加载、STRM 重提与 JSON 持久化</p>
      </div>
      <div class="admin-section-actions">
        <n-button
          size="tiny"
          secondary
          :loading="miExporting"
          :disabled="pluginEnabled === false || !loaded || !!loadError"
          :title="actionBlockedTitle()"
          @click="runMediaInfoExport"
        >
          批量备份 JSON
        </n-button>
        <n-button
          size="tiny"
          secondary
          :loading="miRestoring"
          :disabled="pluginEnabled === false || !loaded || !!loadError"
          :title="actionBlockedTitle()"
          @click="runMediaInfoRestore"
        >
          批量恢复 JSON
        </n-button>
        <n-button size="tiny" type="primary" :loading="miSaving" :disabled="!loaded || !!loadError" @click="saveMediaInfoCfg">保存</n-button>
      </div>
    </div>
    <div
      v-if="loadError"
      class="mb-3 admin-well px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
    >
      <span>{{ loadError }}</span>
      <n-button size="tiny" secondary @click="load">重试</n-button>
    </div>
    <div v-if="pluginEnabled === false" class="mb-3 admin-well px-3 py-2 text-xs text-ink-muted">
      插件当前处于禁用状态：仍可查看并保存配置；批量备份 / 恢复等操作需先启用 MediaInfoKeeper 插件。
    </div>
    <div
      :inert="!loaded || !!loadError"
      :class="(!loaded || !!loadError) ? 'opacity-60 pointer-events-none select-none' : ''"
    >
      <n-form label-placement="top" size="small" class="space-y-1">
      <n-form-item label="MediaInfo JSON 根路径 / 模板（支持 {Path} / {Library} / {TMDB}；只读目录自动回退 DATA_DIR/mediainfo/fallback）">
        <div class="flex gap-2 w-full">
          <n-input
            v-model:value="miCfg.mediainfo_json_root_folder"
            aria-label="MediaInfo JSON 根路径 / 模板"
            placeholder="留空表示默认 <DATA_DIR>/mediainfo"
          />
          <n-button secondary aria-label="选择 MediaInfo JSON 存储根目录" @click="pickerOpen = true">选择</n-button>
        </div>
      </n-form-item>
      <div class="grid grid-cols-2 gap-3">
        <n-form-item label="异步提取并发数">
          <n-input-number
            v-model:value="miCfg.max_concurrent_count"
            aria-label="异步提取并发数"
            :min="1"
            :max="20"
            class="w-full"
          />
        </n-form-item>
        <n-form-item label="失败重试次数">
          <n-input-number
            v-model:value="miCfg.extract_mediainfo_attempt_count"
            aria-label="失败重试次数"
            :min="1"
            :max="10"
            class="w-full"
          />
        </n-form-item>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 pt-1">
        <n-checkbox v-model:checked="miCfg.enable_mediainfo_prefetch">播放时 5 秒后预加载下一集</n-checkbox>
        <n-checkbox v-model:checked="miCfg.extract_mediainfo_on_item_detail">打开详情页按需提取缺失信息</n-checkbox>
        <n-checkbox v-model:checked="miCfg.watch_strm_content_changes">.strm 内容变更时自动重提</n-checkbox>
        <n-checkbox v-model:checked="miCfg.delete_mediainfo_json_on_remove">条目移除时联动删除持久化 JSON</n-checkbox>
      </div>
      </n-form>
    </div>

    <DirectoryPicker
      v-model:show="pickerOpen"
      title="选择 MediaInfo JSON 存储根目录"
      :selected-paths="miCfg.mediainfo_json_root_folder ? [miCfg.mediainfo_json_root_folder] : []"
      @select="onPickerSelect"
    />
  </section>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { NButton, NCheckbox, NForm, NFormItem, NInput, NInputNumber, useMessage } from 'naive-ui'
import {
  exportMediaInfo,
  getMediaInfoConfig,
  restoreMediaInfo,
  updateMediaInfoConfig,
} from '../../../api/client'
import DirectoryPicker from '../../DirectoryPicker.vue'

const props = withDefaults(defineProps<{ pluginEnabled?: boolean }>(), { pluginEnabled: true })
const message = useMessage()
const loaded = ref(false)
const loadError = ref('')
const pickerOpen = ref(false)
const miSaving = ref(false)
const miExporting = ref(false)
const miRestoring = ref(false)
const dirty = ref(false)
let responseSeq = 0
let applying = false
let editVersion = 0
const miCfg = reactive<any>({
  enable_mediainfo_prefetch: true,
  extract_mediainfo_on_item_detail: false,
  delete_mediainfo_json_on_remove: false,
  watch_strm_content_changes: true,
  mediainfo_json_root_folder: '',
  extract_mediainfo_attempt_count: 3,
  max_concurrent_count: 1,
})

watch(
  miCfg,
  () => {
    if (!applying) {
      editVersion += 1
      dirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)

function applyMediaInfo(src: any) {
  applying = true
  try {
    Object.assign(miCfg, src)
  } finally {
    applying = false
  }
}

function onPickerSelect(path: string) {
  miCfg.mediainfo_json_root_folder = path
  pickerOpen.value = false
}

async function load() {
  if (dirty.value) return
  const seq = ++responseSeq
  const versionAtStart = editVersion
  loaded.value = false
  loadError.value = ''
  try {
    const mi = await getMediaInfoConfig()
    if (seq !== responseSeq) return
    if (!dirty.value && editVersion === versionAtStart) {
      applyMediaInfo(mi)
      dirty.value = false
    }
    loaded.value = true
  } catch (e: any) {
    if (seq !== responseSeq) return
    loadError.value = e?.message || '加载 MediaInfo 配置失败'
    loaded.value = false
    message.error(loadError.value)
  }
}

function actionBlockedTitle(): string | undefined {
  if (props.pluginEnabled === false) return '请先启用 MediaInfoKeeper 插件'
  if (!loaded.value || loadError.value) return '配置尚未加载成功，暂不能执行'
  return undefined
}

async function saveMediaInfoCfg() {
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  miSaving.value = true
  const versionAtSave = editVersion
  try {
    // `enabled` is owned by the plugin master switch; omit it so a stale form
    // snapshot can never flip the switch while saving sibling options.
    const payload: Record<string, any> = { ...miCfg }
    delete payload.enabled
    const saved = await updateMediaInfoConfig(payload)
    responseSeq += 1
    if (editVersion === versionAtSave) {
      applyMediaInfo(saved)
      dirty.value = false
    }
    loaded.value = true
    loadError.value = ''
    message.success('MediaInfo 持久化配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    miSaving.value = false
  }
}

async function runMediaInfoExport() {
  if (props.pluginEnabled === false) {
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能执行')
    return
  }
  miExporting.value = true
  try {
    await exportMediaInfo({})
    message.success('MediaInfo 批量备份任务已提交到后台队列')
  } catch (e: any) {
    message.error(e.message || '启动备份失败')
  } finally {
    miExporting.value = false
  }
}

async function runMediaInfoRestore() {
  if (props.pluginEnabled === false) {
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能执行')
    return
  }
  miRestoring.value = true
  try {
    await restoreMediaInfo({})
    message.success('MediaInfo 批量恢复任务已提交到后台队列')
  } catch (e: any) {
    message.error(e.message || '启动恢复失败')
  } finally {
    miRestoring.value = false
  }
}

defineExpose({ load })
</script>
