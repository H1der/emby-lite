<template>
  <n-modal v-model:show="show" preset="card" :title="editingLibId ? '编辑媒体库' : '新建媒体库'" class="max-w-lg">
    <n-form @submit.prevent="saveLibrary">
      <n-form-item label="媒体库名称">
        <n-input v-model:value="libForm.name" placeholder="例如：电影 / 动漫" />
      </n-form-item>
      <n-form-item label="类型">
        <n-select v-model:value="libForm.kind" :options="kindOptions" />
      </n-form-item>
      <n-form-item label="媒体目录">
        <div class="w-full space-y-2.5">
          <div class="flex items-center justify-between gap-2">
            <n-button type="primary" secondary size="small" @click="showDirPicker = true">
              浏览并选择目录
            </n-button>
            <span class="text-xs text-ink-muted">支持添加多个根目录</span>
          </div>

          <div
            v-if="libForm.paths.length === 0"
            class="rounded-xl border border-dashed border-[var(--border-strong)] p-3 text-xs text-ink-muted text-center"
          >
            暂未选择目录，请点击上方“浏览并选择目录”
          </div>
          <div v-else class="space-y-1.5">
            <div
              v-for="(p, idx) in libForm.paths"
              :key="p"
              class="flex items-center justify-between gap-2 px-3 py-1.5 rounded-xl neu-inset text-xs"
            >
              <span class="font-mono text-ink truncate" :title="p">{{ p }}</span>
              <n-button size="tiny" type="error" quaternary :aria-label="'移除目录 ' + p" @click="removeLibPath(idx)">移除</n-button>
            </div>
          </div>
        </div>
      </n-form-item>
      <n-form-item v-if="libForm.kind !== 'boxsets'" label="自动刷新（实时监控与定时扫描）">
        <div class="w-full space-y-2.5">
          <div>
            <n-checkbox v-model:checked="libForm.enable_realtime_monitor">启用实时监控（EnableRealtimeMonitor）</n-checkbox>
            <div class="text-[11px] text-ink-muted pl-6 mt-0.5">
              监听媒体库目录变动，新影片入库、重命名或删除后在防抖延迟后自动局部增量刷新；支持 <code class="font-mono">.ignore</code> 忽略目录。
            </div>
          </div>
          <div>
            <div class="text-xs text-ink-secondary mb-1">单库独立定时扫描计划（可选，独立于全局 12 小时计划任务）</div>
            <n-select v-model:value="libForm.scan_schedule" :options="scheduleOptions" />
          </div>
        </div>
      </n-form-item>
      <n-form-item v-if="libForm.kind !== 'boxsets'" label="元数据与图片获取源（对照 Jellyfin，按库独立配置）">
        <div class="w-full space-y-3">
          <div class="rounded-xl neu-inset p-3 space-y-2">
            <div class="text-xs font-semibold text-ink">元数据下载器（勾选启用，↑/↓ 调整优先级）</div>
            <div
              v-for="(fid, fIdx) in libForm.metadata_options.metadata_fetcher_order"
              :key="'mf-' + fid"
              class="flex items-center justify-between gap-2 py-1"
            >
              <div class="min-w-0">
                <n-checkbox
                  :checked="libForm.metadata_options.metadata_fetchers.includes(fid)"
                  @update:checked="(val: boolean) => toggleFetcher(libForm.metadata_options.metadata_fetchers, fid, val)"
                >
                  <span class="text-xs text-ink font-medium">{{ metadataFetcherMeta[fid]?.label || fid }}</span>
                </n-checkbox>
                <div class="text-[11px] text-ink-muted pl-6">{{ metadataFetcherMeta[fid]?.desc || '' }}</div>
              </div>
              <div class="flex items-center gap-0.5 shrink-0">
                <n-button
                  size="tiny"
                  quaternary
                  :disabled="fIdx === 0"
                  :aria-label="'上移 ' + (metadataFetcherMeta[fid]?.label || fid)"
                  @click="moveFetcherOrder(libForm.metadata_options.metadata_fetcher_order, fIdx, -1)"
                >↑</n-button>
                <n-button
                  size="tiny"
                  quaternary
                  :disabled="fIdx === libForm.metadata_options.metadata_fetcher_order.length - 1"
                  :aria-label="'下移 ' + (metadataFetcherMeta[fid]?.label || fid)"
                  @click="moveFetcherOrder(libForm.metadata_options.metadata_fetcher_order, fIdx, 1)"
                >↓</n-button>
              </div>
            </div>
            <div class="pt-1 border-t border-[var(--border)]">
              <n-checkbox v-model:checked="libForm.metadata_options.auto_scrape_on_scan">
                <span class="text-xs text-ink">扫描有新增/变更后自动触发 TMDB 刮削</span>
              </n-checkbox>
            </div>
          </div>

          <div class="rounded-xl neu-inset p-3 space-y-2">
            <div class="flex items-center justify-between gap-2">
              <span class="text-xs font-semibold text-ink">图片获取程序（勾选启用，↑/↓ 调整优先级）</span>
              <n-tag size="tiny" :type="dash.ffmpeg_available ? 'success' : 'default'">
                {{ dash.ffmpeg_available ? 'FFmpeg 可用' : '未检测到 FFmpeg' }}
              </n-tag>
            </div>
            <div
              v-for="(fid, fIdx) in libForm.metadata_options.image_fetcher_order"
              :key="'if-' + fid"
              class="flex items-center justify-between gap-2 py-1"
            >
              <div class="min-w-0">
                <n-checkbox
                  :checked="libForm.metadata_options.image_fetchers.includes(fid)"
                  @update:checked="(val: boolean) => toggleFetcher(libForm.metadata_options.image_fetchers, fid, val)"
                >
                  <span class="text-xs text-ink font-medium">{{ imageFetcherMeta[fid]?.label || fid }}</span>
                </n-checkbox>
                <div class="text-[11px] text-ink-muted pl-6">{{ imageFetcherMeta[fid]?.desc || '' }}</div>
              </div>
              <div class="flex items-center gap-0.5 shrink-0">
                <n-button
                  size="tiny"
                  quaternary
                  :disabled="fIdx === 0"
                  :aria-label="'上移 ' + (imageFetcherMeta[fid]?.label || fid)"
                  @click="moveFetcherOrder(libForm.metadata_options.image_fetcher_order, fIdx, -1)"
                >↑</n-button>
                <n-button
                  size="tiny"
                  quaternary
                  :disabled="fIdx === libForm.metadata_options.image_fetcher_order.length - 1"
                  :aria-label="'下移 ' + (imageFetcherMeta[fid]?.label || fid)"
                  @click="moveFetcherOrder(libForm.metadata_options.image_fetcher_order, fIdx, 1)"
                >↓</n-button>
              </div>
            </div>
            <div class="text-[11px] text-ink-muted pt-1 border-t border-[var(--border)]">
              默认仅启用本地伴生图片与 TMDB，不会对每个入库视频执行 FFmpeg 截帧；按需为无元数据/自制视频库开启「内嵌图像提取器」或「视频画面截帧」即可。
            </div>
          </div>
        </div>
      </n-form-item>
      <n-form-item v-if="libForm.kind !== 'boxsets'" label="自动组合">
        <div class="w-full space-y-2.5">
          <div>
            <n-checkbox v-model:checked="libForm.auto_merge_versions">自动合并多版本影片与单集</n-checkbox>
            <div class="text-[11px] text-ink-muted pl-6 mt-0.5">
              同目录多版本命名（如 4K / 1080p）或相同 TMDB/IMDb ID 的影片与同集多版本将自动合并为一个条目。
            </div>
          </div>
          <div v-if="libForm.kind === 'tvshows' || libForm.kind === 'mixed'">
            <n-checkbox v-model:checked="libForm.auto_group_series">自动合并分布在多个文件夹中的剧集</n-checkbox>
            <div class="text-[11px] text-ink-muted pl-6 mt-0.5">
              如果启用，分布在此媒体库中多个文件夹中的剧集（含不同季目录）将自动合并为一部。
            </div>
          </div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-2 border-t border-[var(--border)]">
            <div v-if="libForm.kind === 'movies' || libForm.kind === 'mixed'">
              <div class="text-[11px] text-ink-muted mb-1">电影多版本合并范围</div>
              <n-select v-model:value="libForm.metadata_options.merge_movies_scope" size="small" :options="libMovieScopeOptions" />
            </div>
            <div v-if="libForm.kind === 'tvshows' || libForm.kind === 'mixed'">
              <div class="text-[11px] text-ink-muted mb-1">剧集多版本合并范围</div>
              <n-select v-model:value="libForm.metadata_options.merge_series_scope" size="small" :options="libSeriesScopeOptions" />
            </div>
          </div>
        </div>
      </n-form-item>
      <n-form-item v-if="libForm.kind !== 'boxsets'" label="入库自动化与豆瓣增强">
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 w-full">
          <n-checkbox v-model:checked="libForm.metadata_options.ingest_extract_mediainfo">入库自动提取并持久化 MediaInfo</n-checkbox>
          <n-checkbox v-model:checked="libForm.metadata_options.ingest_refresh_metadata">入库后自动刷新元数据</n-checkbox>
          <n-checkbox v-model:checked="libForm.metadata_options.ingest_scan_intro">新集入库自动扫描片头片尾</n-checkbox>
          <n-checkbox v-model:checked="libForm.metadata_options.enable_douban_role">启用豆瓣中文角色名补全</n-checkbox>
          <n-checkbox v-if="libForm.kind === 'movies' || libForm.kind === 'mixed'" v-model:checked="libForm.metadata_options.auto_add_to_collection">自动将同系列电影归入合集</n-checkbox>
        </div>
      </n-form-item>
      <n-form-item label="展示范围（全局默认）">
        <div class="w-full space-y-1.5">
          <div class="grid grid-cols-2 gap-2">
            <n-checkbox v-model:checked="libForm.show_in_my_media">在「我的媒体库」中展示</n-checkbox>
            <n-checkbox v-model:checked="libForm.show_in_resume">在「继续观看」中展示</n-checkbox>
            <n-checkbox v-model:checked="libForm.show_in_sidebar">在「侧边栏」中展示</n-checkbox>
            <n-checkbox v-model:checked="libForm.show_in_latest">在「最近添加」中展示</n-checkbox>
          </div>
          <div class="text-[11px] text-ink-muted">
            关闭后该媒体库将不会在对应板块出现；用户也可以在各自的主屏幕设置中单独隐藏。
          </div>
        </div>
      </n-form-item>
      <n-form-item label="可见性">
        <n-checkbox v-model:checked="libForm.hidden">设为隐藏媒体库（仅管理员或授权用户可见）</n-checkbox>
      </n-form-item>
      <n-button type="primary" block attr-type="submit" :loading="saving" :disabled="saving">
        {{ editingLibId ? '保存修改' : '创建媒体库' }}
      </n-button>
    </n-form>
  </n-modal>

  <DirectoryPicker v-model:show="showDirPicker" :selected-paths="libForm.paths" @select="addLibPath" />
</template>

<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { apiFetch, invalidateApiCache } from '../../../api/client'
import DirectoryPicker from '../../DirectoryPicker.vue'
import { useAdminData } from '../../../composables/useAdminData'
import {
  defaultLibMetadataOptions,
  kindOptions,
  libMovieScopeOptions,
  libSeriesScopeOptions,
  metadataFetcherMeta,
  imageFetcherMeta,
  moveFetcherOrder,
  normalizeLibMetadataOptions,
  scheduleOptions,
  toggleFetcher,
} from '../libraryMeta'

const message = useMessage()
const { dash, loadLibrariesTab } = useAdminData()

const show = ref(false)
const showDirPicker = ref(false)
const editingLibId = ref('')
const saving = ref(false)

const libForm = reactive({
  name: '',
  kind: 'movies',
  paths: [] as string[],
  hidden: false,
  show_in_my_media: true,
  show_in_resume: true,
  show_in_next_up: true,
  show_in_sidebar: true,
  show_in_latest: true,
  auto_merge_versions: true,
  auto_group_series: true,
  enable_realtime_monitor: true,
  scan_schedule: '',
  metadata_options: defaultLibMetadataOptions(),
})

function openCreate() {
  editingLibId.value = ''
  libForm.name = ''
  libForm.kind = 'movies'
  libForm.paths = []
  libForm.hidden = false
  libForm.show_in_my_media = true
  libForm.show_in_resume = true
  libForm.show_in_next_up = true
  libForm.show_in_sidebar = true
  libForm.show_in_latest = true
  libForm.auto_merge_versions = true
  libForm.auto_group_series = true
  libForm.enable_realtime_monitor = true
  libForm.scan_schedule = ''
  libForm.metadata_options = defaultLibMetadataOptions()
  show.value = true
}

function openEdit(lib: any) {
  editingLibId.value = lib.id
  libForm.name = lib.name || ''
  libForm.kind = lib.kind || 'movies'
  libForm.paths = [...(lib.paths || [])]
  libForm.hidden = Boolean(lib.hidden)
  libForm.show_in_my_media = lib.show_in_my_media !== false
  libForm.show_in_resume = lib.show_in_resume !== false
  libForm.show_in_next_up = lib.show_in_next_up !== false
  libForm.show_in_sidebar = lib.show_in_sidebar !== false
  libForm.show_in_latest = lib.show_in_latest !== false
  libForm.auto_merge_versions = lib.auto_merge_versions !== false
  libForm.auto_group_series = lib.auto_group_series !== false
  libForm.enable_realtime_monitor = lib.enable_realtime_monitor !== false
  libForm.scan_schedule = lib.scan_schedule || ''
  libForm.metadata_options = normalizeLibMetadataOptions(lib.metadata_options)
  show.value = true
}

function addLibPath(path: string) {
  if (!path) return
  if (libForm.paths.includes(path)) {
    message.info('该目录已在列表中')
    return
  }
  libForm.paths.push(path)
  message.success('已添加目录')
}

function removeLibPath(idx: number) {
  libForm.paths.splice(idx, 1)
}

async function saveLibrary() {
  if (saving.value) return
  if (!libForm.name.trim() || (libForm.kind !== 'boxsets' && libForm.paths.length === 0)) {
    message.warning('请填写媒体库名称并至少选择一个目录')
    return
  }
  const payload = {
    name: libForm.name.trim(),
    kind: libForm.kind,
    paths: libForm.paths,
    hidden: libForm.hidden,
    show_in_my_media: libForm.show_in_my_media,
    show_in_resume: libForm.show_in_resume,
    show_in_next_up: libForm.show_in_next_up,
    show_in_sidebar: libForm.show_in_sidebar,
    show_in_latest: libForm.show_in_latest,
    auto_merge_versions: libForm.auto_merge_versions,
    auto_group_series: libForm.auto_group_series,
    enable_realtime_monitor: libForm.enable_realtime_monitor,
    scan_schedule: libForm.scan_schedule,
    metadata_options: libForm.metadata_options,
  }
  saving.value = true
  try {
    if (editingLibId.value) {
      const res = await apiFetch(`/api/admin/libraries/${editingLibId.value}`, { method: 'PUT', body: JSON.stringify(payload) })
      const c = res?.consolidated
      const merged = c ? (c.series_merged || 0) + (c.movies_merged || 0) + (c.episodes_merged || 0) : 0
      message.success(merged > 0 ? `媒体库已更新，并自动合并 ${merged} 个重复项` : '媒体库已更新')
    } else {
      await apiFetch('/api/admin/libraries', { method: 'POST', body: JSON.stringify(payload) })
      message.success('媒体库已创建')
    }
    show.value = false
    invalidateApiCache('/api/web/home')
    invalidateApiCache('/emby/')
    window.dispatchEvent(new CustomEvent('emby-lite:home-settings-updated'))
    await loadLibrariesTab()
  } catch (e: any) {
    message.error(e?.message || '保存媒体库失败')
  } finally {
    saving.value = false
  }
}

defineExpose({ openCreate, openEdit })
</script>