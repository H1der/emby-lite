<template>
  <div>
    <div class="grid grid-cols-2 lg:grid-cols-4 gap-4">
      <div class="admin-tile p-4 sm:p-5 space-y-1">
        <div class="text-xs text-ink-muted font-medium">媒体库总数</div>
        <div class="text-2xl sm:text-3xl font-bold text-ink">{{ dash.libraries ?? 0 }}</div>
      </div>
      <div class="admin-tile p-4 sm:p-5 space-y-1">
        <div class="text-xs text-ink-muted font-medium">电影条目</div>
        <div class="text-2xl sm:text-3xl font-bold text-[var(--accent)]">{{ dash.movies ?? 0 }}</div>
      </div>
      <div class="admin-tile p-4 sm:p-5 space-y-1">
        <div class="text-xs text-ink-muted font-medium">剧集 / 单集</div>
        <div class="text-2xl sm:text-3xl font-bold text-[var(--text-secondary)]">
          {{ dash.series ?? 0 }} <span class="text-base font-medium text-ink-muted">/ {{ dash.episodes ?? 0 }}</span>
        </div>
      </div>
      <div class="admin-tile p-4 sm:p-5 space-y-1">
        <div class="text-xs text-ink-muted font-medium">用户 / 活跃播放</div>
        <div class="text-2xl sm:text-3xl font-bold text-[var(--text-primary)]">
          {{ dash.users ?? 0 }} <span class="text-base font-medium text-ink-muted">/ {{ dash.active_streams ?? 0 }}</span>
        </div>
      </div>
    </div>

    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">运行环境与高性能引擎能力</h2>
          <p class="admin-section-desc">服务器信息、数据库、热缓存与媒体探测引擎状态</p>
        </div>
      </div>
      <div class="text-sm text-ink-secondary space-y-2.5">
        <div>
          服务器名称：<strong class="text-ink">{{ dash.server_name }}</strong>
          <span class="text-xs text-ink-muted ml-2 font-mono">ID: {{ dash.server_id }}</span>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <span>主数据库：<strong class="text-ink uppercase">{{ dash.database }}</strong></span>
          <n-tag v-if="dash.database === 'sqlite'" size="tiny" type="info">WAL 读写分离池</n-tag>
          <n-tag v-if="dash.has_fts5" size="tiny" type="success">FTS5 全文检索</n-tag>
          <n-tag v-if="dash.has_trgm" size="tiny" type="success">pg_trgm 模糊搜索</n-tag>
          <span class="text-ink-muted">·</span>
          <span>热缓存后端：<strong class="text-ink uppercase">{{ dash.cache }}</strong></span>
          <span class="text-ink-muted">·</span>
          <span>扫描并发：<strong class="text-ink">{{ dash.scan_concurrency ?? 4 }} 线程</strong></span>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <span>媒体探测与封面引擎：<strong class="text-ink">纯 Go 容器头快探 + FFmpeg 内嵌/截帧提取</strong></span>
          <n-tag size="tiny" :type="dash.ffprobe_available ? 'info' : 'default'">
            {{ dash.ffprobe_available ? 'ffprobe 可用' : 'ffprobe 未安装' }}
          </n-tag>
          <n-tag size="tiny" :type="dash.ffmpeg_available ? 'success' : 'default'">
            {{ dash.ffmpeg_available ? `ffmpeg 封面提取可用（${dash.cover_concurrency ?? 2} 并发）` : 'ffmpeg 未安装（无元数据视频跳过截帧）' }}
          </n-tag>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <span>自动刷新：</span>
          <n-tag size="tiny" :type="dash.monitor?.running ? 'success' : 'default'">
            {{ dash.monitor?.running ? `实时监控中（${dash.monitor?.watched_dirs ?? 0} 目录 · 防抖 ${dash.monitor?.delay_seconds ?? 60}s）` : '实时监控未启动' }}
          </n-tag>
          <n-tag size="tiny" :type="(dash.scheduler?.global_interval_hours ?? 0) > 0 ? 'info' : 'default'">
            {{ (dash.scheduler?.global_interval_hours ?? 0) > 0 ? `全局定时扫描：每 ${dash.scheduler.global_interval_hours} 小时` : '全局定时扫描已关闭' }}
          </n-tag>
          <span v-if="dash.scheduler?.next_global_run_at" class="text-xs text-ink-muted">
            下次计划：{{ formatTime(dash.scheduler.next_global_run_at) }}
          </span>
        </div>
        <div class="flex flex-wrap items-center gap-3 pt-1">
          <span>
            图片缩略图磁盘缓存：<strong class="text-ink">{{ dash.image_cache_files ?? 0 }}</strong> 个文件（{{ formatBytes(dash.image_cache_bytes || 0) }}）
          </span>
          <n-button size="tiny" secondary type="warning" @click="clearCache">清理图片与热缓存</n-button>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { useMessage } from 'naive-ui'
import { invalidateApiCache, apiFetch } from '../../../api/client'
import { useAdminData } from '../../../composables/useAdminData'

const { dash, loadDashboardTab, formatTime, formatBytes } = useAdminData()
const message = useMessage()

async function clearCache() {
  const res = await apiFetch('/api/admin/cache/clear', { method: 'POST' })
  invalidateApiCache()
  message.success(`已清理 ${res.image_files_cleared ?? 0} 个缩略图缓存文件并清空热缓存`)
  await loadDashboardTab()
}
</script>
