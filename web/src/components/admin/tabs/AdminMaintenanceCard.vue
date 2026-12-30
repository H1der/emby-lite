<template>
  <section class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">重建数据库索引（一键数据库维护）</h2>
        <p class="admin-section-desc">无损索引与数据清理</p>
      </div>
      <div class="admin-section-actions">
        <n-button
          size="small"
          type="warning"
          secondary
          :disabled="!masterEnabled"
          :title="masterEnabled ? undefined : '请先启用 MediaInfoKeeper 插件'"
          @click="openConfirm"
        >
          <template #icon><IconZap class="w-3.5 h-3.5" aria-hidden="true" /></template>
          执行维护
        </n-button>
      </div>
    </div>
    <div class="text-xs text-ink-muted leading-relaxed">
      提交后台维护任务，分批重算排序名/拼音、重建 SQLite FTS5 全文检索索引、清理失效本地图记录，并按 TMDB ID 安全合并重复演职员。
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
          <n-button
            size="small"
            type="warning"
            :loading="maintRunning"
            :disabled="!masterEnabled"
            :title="masterEnabled ? undefined : '请先启用 MediaInfoKeeper 插件'"
            @click="confirmRunMaintenance"
          >
            立即执行
          </n-button>
        </div>
      </template>
    </n-modal>
  </section>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { NButton, NModal, useMessage } from 'naive-ui'
import IconZap from '~icons/lucide/zap'
import { runDatabaseMaintenance } from '../../../api/client'

const props = withDefaults(defineProps<{ masterEnabled?: boolean }>(), { masterEnabled: true })
const message = useMessage()
const showMaintConfirm = ref(false)
const maintRunning = ref(false)

function openConfirm() {
  if (!props.masterEnabled) {
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
  showMaintConfirm.value = true
}

async function confirmRunMaintenance() {
  if (!props.masterEnabled) {
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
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

defineExpose({ load: async () => {} })
</script>
