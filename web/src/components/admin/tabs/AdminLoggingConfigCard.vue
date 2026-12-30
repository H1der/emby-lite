<template>
  <section class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">日志增强配置</h2>
        <p class="admin-section-desc">系统运行日志的采集与展示方式（插件禁用时保存的配置仍会持久化）</p>
      </div>
      <div class="admin-section-actions">
        <n-button size="tiny" type="primary" :loading="logSaving" :disabled="!loaded || !!loadError" @click="saveLogCfg">保存设置</n-button>
      </div>
    </div>
    <div v-if="loadError" class="mb-3 admin-well px-3 py-2 text-xs text-error flex items-center justify-between gap-3">
      <span>加载失败：{{ loadError }}</span>
      <n-button size="tiny" secondary :loading="loading" @click="load">重试</n-button>
    </div>
    <div
      :inert="!loaded || !!loadError"
      :class="(!loaded || !!loadError) ? 'opacity-60 pointer-events-none select-none' : ''"
      class="space-y-2.5 text-xs"
    >
      <div class="flex flex-wrap items-center gap-4">
        <n-checkbox v-model:checked="logCfg.enable_system_log_reverse">日志倒序展示（最新置顶）</n-checkbox>
        <n-checkbox v-model:checked="logCfg.enable_detailed_network_request_logging">记录详细网络请求日志</n-checkbox>
      </div>
      <n-input
        v-model:value="logCfg.system_log_name_blacklist"
        size="small"
        aria-label="日志来源黑名单"
        placeholder="日志来源黑名单（分号分隔，- 结尾按前缀过滤），例如：HttpClient;TheMovieDb;SessionsService-"
      />
      <div class="text-xs text-ink-muted leading-relaxed">
        配置仅影响系统运行日志的采集与展示方式；插件禁用时保存的配置仍会持久化，重新启用后立即生效。
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { NButton, NCheckbox, NInput, useMessage } from 'naive-ui'
import { getLoggingConfig, updateLoggingConfig } from '../../../api/client'

const message = useMessage()
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const logSaving = ref(false)
const dirty = ref(false)
let responseSeq = 0
let applying = false
let editVersion = 0

const logCfg = reactive({
  system_log_name_blacklist: '',
  enable_detailed_network_request_logging: true,
  enable_system_log_reverse: false,
})

watch(
  logCfg,
  () => {
    if (!applying) {
      editVersion += 1
      dirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)

function applyLogging(src: any) {
  applying = true
  try {
    Object.assign(logCfg, src)
  } finally {
    applying = false
  }
}

async function load() {
  if (dirty.value) return
  const seq = ++responseSeq
  const versionAtStart = editVersion
  loading.value = true
  loaded.value = false
  loadError.value = ''
  try {
    const lc = await getLoggingConfig()
    if (seq !== responseSeq) return
    if (!dirty.value && editVersion === versionAtStart) {
      applyLogging(lc)
      dirty.value = false
    }
    loaded.value = true
  } catch (e: any) {
    if (seq !== responseSeq) return
    loadError.value = e?.message || '加载日志增强配置失败'
    loaded.value = false
    message.error(loadError.value)
  } finally {
    if (seq === responseSeq) loading.value = false
  }
}

async function saveLogCfg() {
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  logSaving.value = true
  const versionAtSave = editVersion
  try {
    const saved = await updateLoggingConfig(logCfg)
    responseSeq += 1
    loading.value = false
    if (editVersion === versionAtSave) {
      applyLogging(saved)
      dirty.value = false
    }
    loaded.value = true
    loadError.value = ''
    message.success('日志配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存日志配置失败')
  } finally {
    logSaving.value = false
  }
}

defineExpose({ load })
</script>
