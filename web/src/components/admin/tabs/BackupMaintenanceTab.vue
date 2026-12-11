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

      <!-- One-Click DB Maintenance -->
      <n-card size="small" title="一键数据库维护">
        <div class="rounded-2xl neu-inset p-4 space-y-4">
          <div class="space-y-1.5">
            <div class="text-sm font-semibold text-ink">无损索引与数据清理</div>
            <div class="text-xs text-ink-muted leading-relaxed">
              提交后台维护任务，分批重算排序名/拼音、重建 SQLite FTS5 全文检索索引、清理失效本地图记录，并按 TMDB ID 安全合并重复演职员。
            </div>
          </div>
          <div>
            <n-button size="small" type="warning" secondary @click="showMaintConfirm = true">
              <template #icon><IconZap class="w-3.5 h-3.5" aria-hidden="true" /></template>
              执行维护
            </n-button>
          </div>
        </div>
      </n-card>
    </div>

    <n-modal
      v-model:show="showMaintConfirm"
      preset="card"
      title="确认执行一键数据库维护？"
      class="max-w-md max-h-[85vh] overflow-y-auto"
    >
      <div class="text-xs text-ink-secondary leading-relaxed space-y-2">
        <p>即将向后台任务队列提交「一键数据库维护」任务，执行以下无损优化：</p>
        <ul class="list-disc pl-5 space-y-1">
          <li>按当前「拼音排序」配置分批重算全部条目的 SortName 与 PinyinInitials</li>
          <li>重建 SQLite FTS5 全文检索索引（PostgreSQL 自动跳过）</li>
          <li>清理磁盘文件已不存在的失效本地图片记录</li>
          <li>按相同 TMDB ID 安全合并重复演职员记录</li>
        </ul>
      </div>
      <template #footer>
        <div class="flex justify-end gap-2">
          <n-button size="small" secondary @click="showMaintConfirm = false">取消</n-button>
          <n-button size="small" type="warning" :loading="maintRunning" @click="confirmRunMaintenance">立即执行</n-button>
        </div>
      </template>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NCard, NModal, useMessage } from 'naive-ui'
import IconZap from '~icons/lucide/zap'
import { apiFetch, getToken, runDatabaseMaintenance } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'

const message = useMessage()
const { confirmAction, confirmCatastrophic } = useConfirm()

const backups = ref<any[]>([])
const backupDir = ref('')
const backupDialect = ref('sqlite')
const showMaintConfirm = ref(false)
const maintRunning = ref(false)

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

async function confirmRunMaintenance() {
  maintRunning.value = true
  try {
    await runDatabaseMaintenance()
    showMaintConfirm.value = false
    message.success('一键数据库维护任务已提交，请在「运维监控 → 后台任务」查看进度')
  } catch (e: any) {
    message.error(e.message || '提交维护任务失败')
  } finally {
    maintRunning.value = false
  }
}

defineExpose({ load })
onMounted(load)
</script>
