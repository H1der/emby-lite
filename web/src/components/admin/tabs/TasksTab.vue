<template>
  <div class="space-y-3">
    <div class="flex items-center justify-between">
      <div class="text-xs text-ink-muted flex items-center gap-2 glass-pill px-3 py-1.5 rounded-full">
        <span
          class="inline-block w-2 h-2 rounded-full"
          :class="sseConnected ? 'bg-[var(--accent)]' : 'bg-[var(--border-strong)]'"
          aria-hidden="true"
        ></span>
        <span>{{ sseConnected ? 'SSE 实时推送已连接' : 'SSE 未连接' }}</span>
      </div>
      <n-button size="small" secondary @click="loadTasks">刷新任务列表</n-button>
    </div>
    <div v-if="tasks.length === 0" class="glass-panel rounded-2xl text-sm text-ink-muted py-10 text-center">
      暂无后台任务记录
    </div>
    <div v-else class="space-y-2.5">
      <n-card v-for="t in tasks" :key="t.id" size="small">
        <div class="space-y-2">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 flex-wrap min-w-0">
              <n-tag size="tiny" :type="taskStatusType(t.status)">{{ taskStatusLabel(t.status) }}</n-tag>
              <span class="text-sm font-semibold text-ink">{{ taskTypeLabel(t.type) }}</span>
              <n-tag v-if="taskLibraryName(t)" size="tiny" type="info">{{ taskLibraryName(t) }}</n-tag>
              <span class="text-xs text-ink-secondary">{{ formatTaskMessage(t) }}</span>
            </div>
            <div class="flex items-center gap-2 flex-wrap shrink-0">
              <n-tag v-if="taskDurationLabel(t)" size="tiny" type="default">
                耗时 {{ taskDurationLabel(t) }}
              </n-tag>
              <span class="text-xs text-ink-muted">
                {{ t.finished_at ? `完成于 ${formatTime(t.finished_at)}` : `创建于 ${formatTime(t.created_at)}` }}
              </span>
              <n-button
                v-if="t.status === 'pending' || t.status === 'running'"
                size="tiny"
                type="error"
                secondary
                :aria-label="'取消任务 ' + taskTypeLabel(t.type)"
                @click="cancelTask(t.id)"
              >
                取消
              </n-button>
            </div>
          </div>
          <n-progress
            v-if="t.total > 0"
            type="line"
            :percentage="Math.min(100, Math.round((t.progress / t.total) * 100))"
            :status="t.status === 'failed' ? 'error' : t.status === 'completed' ? 'success' : 'default'"
            :height="6"
          />
          <div v-if="t.error" class="text-xs text-[var(--text-secondary)]">错误：{{ t.error }}</div>
        </div>
      </n-card>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useMessage } from 'naive-ui'
import { apiFetch } from '../../../api/client'
import { useAdminData } from '../../../composables/useAdminData'

const message = useMessage()
const {
  tasks,
  sseConnected,
  loadTasks,
  formatTime,
  taskLibraryName,
  taskDurationLabel,
  formatTaskMessage,
  taskTypeLabel,
  taskStatusType,
  taskStatusLabel,
} = useAdminData()

async function cancelTask(id: string) {
  await apiFetch(`/api/admin/tasks/${id}/cancel`, { method: 'POST' })
  message.info('已请求取消任务')
}
</script>