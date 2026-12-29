<template>
  <div class="space-y-6 mx-auto w-full max-w-5xl">
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <!-- Backups & Restore -->
      <n-card size="small" title="数据库备份与跨库可移植恢复">
        <template #header-extra>
          <div class="flex gap-1.5">
            <n-button size="tiny" type="primary" @click="createBackup('portable-zip')">+ 可移植 ZIP 备份</n-button>
            <n-button v-if="backupDialect === 'sqlite'" size="tiny" secondary @click="createBackup('sqlite-db')">
              + SQLite 快照
            </n-button>
          </div>
        </template>
        <div class="text-xs text-ink-muted mb-3">
          可移植 ZIP 归档支持 <strong>SQLite ↔ PostgreSQL</strong> 跨库迁移恢复。目录：<code>{{ backupDir }}</code>
        </div>
        <div v-if="backups.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无备份归档</div>
        <div v-else class="space-y-2 max-h-96 overflow-y-auto">
          <div
            v-for="b in backups"
            :key="b.filename"
            class="rounded-xl neu-inset p-3 flex items-center justify-between gap-2"
          >
            <div class="min-w-0">
              <div class="text-xs font-mono font-medium text-ink truncate">{{ b.filename }}</div>
              <div class="text-xs text-ink-muted">{{ b.format }} · {{ (b.size / 1024).toFixed(1) }} KB</div>
            </div>
            <div class="flex items-center gap-1 shrink-0">
              <n-button size="tiny" secondary @click="downloadBackup(b.filename)">下载</n-button>
              <n-button v-if="b.format === 'portable-zip'" size="tiny" type="warning" secondary @click="restoreBackup(b.filename)">
                恢复
              </n-button>
              <n-button size="tiny" type="error" quaternary @click="deleteBackup(b.filename)">删</n-button>
            </div>
          </div>
        </div>
      </n-card>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NCard, useMessage } from 'naive-ui'
import { apiFetch, getToken } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'

const message = useMessage()
const { confirmAction, confirmCatastrophic } = useConfirm()

const backups = ref<any[]>([])
const backupDir = ref('')
const backupDialect = ref('sqlite')

async function load() {
  const b = await apiFetch('/api/admin/backups')
  backups.value = b.items || []
  backupDir.value = b.backup_dir || ''
  backupDialect.value = b.dialect || 'sqlite'
}

async function createBackup(format: string) {
  try {
    await apiFetch('/api/admin/backups', { method: 'POST', body: JSON.stringify({ format }) })
    message.success('备份已创建')
    await load()
  } catch (e: any) {
    message.error(e.message || '备份失败')
  }
}

function downloadBackup(filename: string) {
  window.open(`/api/admin/backups/${encodeURIComponent(filename)}/download?api_key=${encodeURIComponent(getToken())}`, '_blank')
}

async function restoreBackup(filename: string) {
  const ok = await confirmCatastrophic({
    title: '从备份恢复数据库',
    content: `将用备份「${filename}」覆盖当前数据库中的用户、条目、观看进度与设置。当前数据会被替换且无法找回，建议先创建一份新备份。`,
    positiveText: '确认覆盖数据库',
  })
  if (!ok) return
  try {
    const res = await apiFetch(`/api/admin/backups/${encodeURIComponent(filename)}/restore`, {
      method: 'POST',
      body: JSON.stringify({ confirm: true }),
    })
    message.success(`恢复完成（用户 ${res.counts?.users ?? 0}，条目 ${res.counts?.items ?? 0}）`)
    await load()
  } catch (e: any) {
    message.error(e.message || '恢复失败')
  }
}

async function deleteBackup(filename: string) {
  const ok = await confirmAction({
    title: '删除备份',
    content: `将永久删除备份文件「${filename}」。`,
    positiveText: '删除',
  })
  if (!ok) return
  await apiFetch(`/api/admin/backups/${encodeURIComponent(filename)}`, { method: 'DELETE' })
  message.success('备份已删除')
  await load()
}


defineExpose({ load })
onMounted(load)
</script>
