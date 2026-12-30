<template>
  <div class="grid grid-cols-1 lg:grid-cols-2 lg:divide-x lg:divide-[var(--border)]">
    <section class="pb-6 border-b border-[var(--border)] lg:border-b-0 lg:pb-0 lg:pr-8">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">系统运行日志</h2>
          <p class="admin-section-desc">内存环形缓冲 + /System/Logs</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" secondary :loading="logLoading" @click="loadLogEntries">刷新日志</n-button>
        </div>
      </div>
      <div class="admin-well p-2.5 font-mono text-xs max-h-[420px] overflow-y-auto space-y-1 text-ink-secondary">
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
    </section>

    <section class="pt-6 lg:pt-0 lg:pl-8">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">管理员操作审计日志</h2>
          <p class="admin-section-desc">管理员关键操作与目标对象记录</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" secondary @click="loadAuditLogs">刷新</n-button>
        </div>
      </div>
      <div v-if="auditLogs.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无审计日志</div>
      <div v-else class="admin-list max-h-[480px] overflow-y-auto overflow-x-hidden">
        <div
          v-for="log in auditLogs"
          :key="log.id"
          class="admin-row"
        >
          <div class="min-w-0 flex-1 truncate">
            <span class="text-[var(--accent)] font-mono font-medium">{{ log.action }}</span>
            <span class="text-ink-secondary ml-1.5">{{ log.username || 'admin' }}</span>
            <span class="text-ink-muted ml-1.5">{{ log.target_id }}</span>
          </div>
          <span class="text-xs text-ink-muted shrink-0">{{ formatTime(log.created_at) }}</span>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton } from 'naive-ui'
import { apiFetch, getLoggingEntries } from '../../../api/client'

const auditLogs = ref<any[]>([])
const logLoading = ref(false)
const logEntries = ref<any[]>([])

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

async function load() {
  await Promise.all([loadAuditLogs(), loadLogEntries()])
}

defineExpose({ load })
onMounted(load)
</script>
