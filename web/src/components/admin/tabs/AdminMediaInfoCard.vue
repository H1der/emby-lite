<template>
  <n-card size="small" title="MediaInfo 持久化、预加载与蓝光探测">
    <template #header-extra>
      <div class="flex items-center gap-1.5">
        <n-button size="tiny" secondary :loading="miExporting" @click="runMediaInfoExport">批量备份 JSON</n-button>
        <n-button size="tiny" secondary :loading="miRestoring" @click="runMediaInfoRestore">批量恢复 JSON</n-button>
        <n-button size="tiny" type="primary" :loading="miSaving" @click="saveMediaInfoCfg">保存</n-button>
      </div>
    </template>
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

    <DirectoryPicker
      v-model:show="pickerOpen"
      title="选择 MediaInfo JSON 存储根目录"
      :selected-paths="miCfg.mediainfo_json_root_folder ? [miCfg.mediainfo_json_root_folder] : []"
      @select="onPickerSelect"
    />
  </n-card>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { NButton, NCard, NCheckbox, NForm, NFormItem, NInput, NInputNumber, useMessage } from 'naive-ui'
import {
  exportMediaInfo,
  getMediaInfoConfig,
  restoreMediaInfo,
  updateMediaInfoConfig,
} from '../../../api/client'
import DirectoryPicker from '../../DirectoryPicker.vue'

const message = useMessage()
const pickerOpen = ref(false)
const miSaving = ref(false)
const miExporting = ref(false)
const miRestoring = ref(false)
const miCfg = reactive<any>({
  enable_mediainfo_prefetch: true,
  extract_mediainfo_on_item_detail: false,
  delete_mediainfo_json_on_remove: false,
  watch_strm_content_changes: true,
  mediainfo_json_root_folder: '',
  extract_mediainfo_attempt_count: 3,
  max_concurrent_count: 1,
})

function onPickerSelect(path: string) {
  miCfg.mediainfo_json_root_folder = path
  pickerOpen.value = false
}

async function load() {
  const mi = await getMediaInfoConfig().catch(() => null)
  if (mi) Object.assign(miCfg, mi)
}

async function saveMediaInfoCfg() {
  miSaving.value = true
  try {
    const saved = await updateMediaInfoConfig(miCfg)
    Object.assign(miCfg, saved)
    message.success('MediaInfo 持久化配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    miSaving.value = false
  }
}

async function runMediaInfoExport() {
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
onMounted(load)
</script>
