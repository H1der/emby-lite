<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">全局基础配置</h2>
        <p class="admin-section-desc">服务器显示名称、Emby 演员元数据目录与全局定时扫描计划</p>
      </div>
    </div>
    <n-form label-placement="top" class="max-w-2xl" @submit.prevent="saveSettings">
      <n-form-item label="服务器显示名称">
        <n-input v-model:value="settingsForm.server_name" />
      </n-form-item>
      <n-form-item label="Emby 元数据目录（共享/复用 metadata/people 演员头像）">
        <div class="w-full space-y-2">
          <div class="flex items-center gap-2">
            <n-button size="small" type="primary" secondary @click="showMetaDirPicker = true">
              选择目录
            </n-button>
            <n-button v-if="settingsForm.emby_metadata_dir" size="small" quaternary @click="settingsForm.emby_metadata_dir = ''">
              清除
            </n-button>
            <n-tag v-if="settingsForm.emby_metadata_dir && settingsStatus.exists" size="tiny" :type="settingsStatus.writable ? 'success' : 'info'">
              {{ settingsStatus.writable ? '可读写 (:rw)' : '仅只读 (:ro)' }}
            </n-tag>
            <n-tag v-else-if="settingsForm.emby_metadata_dir && !settingsStatus.exists" size="tiny" type="warning">
              目录不存在
            </n-tag>
          </div>
          <div class="admin-well px-3 py-2 text-xs font-mono text-ink-secondary truncate">
            {{ settingsForm.emby_metadata_dir || '未配置（可挂载原 Emby 的 metadata 或 metadata/people 目录）' }}
          </div>
        </div>
      </n-form-item>
      <n-form-item>
        <n-checkbox v-model:checked="settingsForm.emby_metadata_writeback">
          目录可写时，将 TMDB 新获取的演员头像按 Emby 规范补写到 metadata/people（只补缺、绝不覆盖原文件）
        </n-checkbox>
      </n-form-item>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1">
        <n-form-item label="实时监控防抖延迟（秒，对照 Jellyfin 默认 60s）">
          <n-input-number v-model:value="settingsForm.library_monitor_delay" :min="1" :max="3600" class="w-full" />
        </n-form-item>
        <n-form-item label="全局定时扫描间隔（小时，0 表示关闭，默认 12h）">
          <n-input-number v-model:value="settingsForm.scheduled_refresh_hours" :min="0" :max="720" class="w-full" />
        </n-form-item>
      </div>
      <div class="text-xs text-ink-muted mb-4 space-y-1">
        <div>
          文件变更后等待防抖延迟无新写入即自动触发局部增量刷新，避免大文件复制或下载未完成时重复扫描；同时兼容 Jellyfin/Emby 的
          <code class="font-mono">/Library/Media/Updated</code> 与 <code class="font-mono">/ScheduledTasks</code> 接口。
        </div>
        <div v-if="settingsMonitorStatus">
          当前状态：实时监听 {{ settingsMonitorStatus.watched_dirs ?? 0 }} 个目录
          <span v-if="settingsSchedulerStatus?.next_global_run_at"> · 下次全局扫描：{{ formatTime(settingsSchedulerStatus.next_global_run_at) }}</span>
        </div>
      </div>
      <n-button type="primary" attr-type="submit">保存设置</n-button>
    </n-form>

    <DirectoryPicker
      v-model:show="showMetaDirPicker"
      :selected-paths="settingsForm.emby_metadata_dir ? [settingsForm.emby_metadata_dir] : []"
      @select="selectMetaDir"
    />
  </div>
</template>

<script setup lang="ts">
import { useAdminData } from '../../../composables/useAdminData'
import DirectoryPicker from '../../DirectoryPicker.vue'

const {
  settingsForm,
  settingsStatus,
  settingsMonitorStatus,
  settingsSchedulerStatus,
  showMetaDirPicker,
  selectMetaDir,
  saveSettings,
  formatTime,
} = useAdminData()
</script>
