<template>
  <div class="space-y-6 mx-auto w-full max-w-5xl">
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <n-card size="small" title="系统运行日志（内存环形缓冲 + /System/Logs）">
        <template #header-extra>
          <div class="flex items-center gap-1.5">
            <n-button size="tiny" secondary :loading="logLoading" @click="loadLogEntries">刷新日志</n-button>
            <n-button size="tiny" type="primary" :loading="logSaving" @click="saveLogCfg">保存设置</n-button>
          </div>
        </template>
        <div class="space-y-2.5 text-xs">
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
          <div class="rounded-xl neu-inset p-2.5 font-mono text-xs max-h-[420px] overflow-y-auto space-y-1 text-ink-secondary">
            <div v-if="logEntries.length === 0" class="text-center py-6 text-ink-muted font-sans">暂无已捕获日志</div>
            <div v-for="(e, idx) in logEntries" :key="idx" class="break-all leading-snug">
              <span class="text-ink-muted">{{ e.timestamp }}</span>
              <span
                class="ml-1.5 font-semibold"
                :class="e.level === 'ERROR' ? 'text-[var(--text-secondary)]' : e.level === 'WARN' ? 'text-[var(--text-muted)]' : 'text-[var(--accent)]'"
              >
                [{{ e.level }}]
              </span>
              <span v-if="e.source" class="ml-1 text-[var(--accent)]">{{ e.source }}:</span>
              <span class="ml-1 text-ink">{{ e.message }}</span>
            </div>
          </div>
        </div>
      </n-card>

      <n-card size="small" title="管理员操作审计日志">
        <template #header-extra>
          <n-button size="tiny" secondary @click="loadAuditLogs">刷新</n-button>
        </template>
        <div v-if="auditLogs.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无审计日志</div>
        <div v-else class="space-y-1.5 max-h-[480px] overflow-y-auto">
          <div
            v-for="log in auditLogs"
            :key="log.id"
            class="rounded-xl neu-inset px-3 py-2 text-xs flex items-center justify-between gap-2"
          >
            <div class="min-w-0 truncate">
              <span class="text-[var(--accent)] font-mono font-medium">{{ log.action }}</span>
              <span class="text-ink-secondary ml-1.5">{{ log.username || 'admin' }}</span>
              <span class="text-ink-muted ml-1.5">{{ log.target_id }}</span>
            </div>
            <span class="text-xs text-ink-muted shrink-0">{{ formatTime(log.created_at) }}</span>
          </div>
        </div>
      </n-card>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { NButton, NCard, NCheckbox, NInput, useMessage } from 'naive-ui'
import { apiFetch, getLoggingConfig, getLoggingEntries, updateLoggingConfig } from '../../../api/client'

const message = useMessage()
const auditLogs = ref<any[]>([])
const logSaving = ref(false)
const logLoading = ref(false)
const logEntries = ref<any[]>([])
const logCfg = reactive({
  system_log_name_blacklist: '',
  enable_detailed_network_request_logging: true,
  enable_system_log_reverse: false,
})

function formatTime(iso: string) {
  return iso ? new Date(iso).toLocaleString() : ''
}

async function loadAuditLogs() {
  const a = await apiFetch('/api/admin/audit-logs')
  auditLogs.value = a.items || []
}

async function loadLogEntries() {
  logLoading.value = true
  try {
    const res = await getLoggingEntries(200)
    logEntries.value = res.entries || []
  } catch {
    // ignore
  } finally {
    logLoading.value = false
  }
}

async function saveLogCfg() {
  logSaving.value = true
  try {
    const saved = await updateLoggingConfig(logCfg)
    Object.assign(logCfg, saved)
    message.success('日志配置已保存')
    await loadLogEntries()
  } catch (e: any) {
    message.error(e.message || '保存日志配置失败')
  } finally {
    logSaving.value = false
  }
}

async function load() {
  const [lc] = await Promise.all([
    getLoggingConfig().catch(() => null),
    loadAuditLogs(),
  ])
  if (lc) Object.assign(logCfg, lc)
  await loadLogEntries()
}

defineExpose({ load })
onMounted(load)
</script>
