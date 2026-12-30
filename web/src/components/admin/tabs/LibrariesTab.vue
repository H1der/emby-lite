<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <p class="admin-section-desc">点击上下箭头调整全局默认排序（同时生效于 Web 端与 Emby 客户端）</p>
      </div>
      <div class="admin-section-actions">
        <n-button type="primary" size="small" @click="libModalRef?.openCreate()">
          <template #icon><IconPlus class="w-4 h-4" aria-hidden="true" /></template>
          新建媒体库
        </n-button>
      </div>
    </div>
    <StateBlock v-if="libraries.length === 0" title="暂无媒体库" description="点击右上角「新建媒体库」添加一个媒体目录。">
      <n-button type="primary" @click="libModalRef?.openCreate()">新建媒体库</n-button>
    </StateBlock>
    <div v-else class="admin-list">
      <div v-for="(lib, idx) in libraries" :key="lib.id" class="admin-row flex-wrap">
        <div class="flex items-start gap-2.5 min-w-0 basis-full lg:basis-auto lg:flex-1">
              <div class="flex flex-col items-center gap-0.5 pt-0.5 shrink-0">
                <div class="flex items-center gap-0.5">
                  <n-button
                    size="tiny"
                    quaternary
                    :disabled="idx === 0 || reorderingLibs"
                    title="上移"
                    :aria-label="'上移媒体库 ' + lib.name"
                    @click="moveLibrary(idx, -1)"
                  >
                    <template #icon><IconArrowUp class="w-3 h-3" aria-hidden="true" /></template>
                  </n-button>
                  <n-button
                    size="tiny"
                    quaternary
                    :disabled="idx === libraries.length - 1 || reorderingLibs"
                    title="下移"
                    :aria-label="'下移媒体库 ' + lib.name"
                    @click="moveLibrary(idx, 1)"
                  >
                    <template #icon><IconArrowDown class="w-3 h-3" aria-hidden="true" /></template>
                  </n-button>
                </div>
              </div>
              <div class="min-w-0 flex-1">
                <div class="font-semibold text-ink flex items-center flex-wrap gap-1.5">
                  <span class="break-all">{{ lib.name }}</span>
                  <n-tag size="tiny" type="info">{{ lib.kind }}</n-tag>
                  <n-tag v-if="lib.enable_realtime_monitor && lib.kind !== 'boxsets'" size="tiny" type="success">实时监控</n-tag>
                  <n-tag v-if="lib.scan_schedule && lib.scan_schedule !== 'off' && lib.kind !== 'boxsets'" size="tiny" type="info">
                    定时: {{ formatScheduleLabel(lib.scan_schedule) }}
                  </n-tag>
                  <n-tag v-if="lib.auto_merge_versions && lib.kind !== 'boxsets'" size="tiny" type="default">多版本合并</n-tag>
                  <n-tag v-if="lib.auto_group_series && (lib.kind === 'tvshows' || lib.kind === 'mixed')" size="tiny" type="default">跨目录剧集合并</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && libHasImageFetcher(lib, 'embedded')" size="tiny" type="info">内嵌封面</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && libHasImageFetcher(lib, 'screen_grabber')" size="tiny" type="info">视频截帧</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && lib.metadata_options?.auto_scrape_on_scan" size="tiny" type="success">入库自动刮削</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && lib.metadata_options?.ingest_extract_mediainfo" size="tiny" type="info">入库提取MediaInfo</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && lib.metadata_options?.ingest_scan_intro" size="tiny" type="info">入库扫片头</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && lib.metadata_options?.enable_douban_role" size="tiny" type="success">豆瓣角色</n-tag>
                  <n-tag v-if="lib.kind !== 'boxsets' && lib.metadata_options?.auto_add_to_collection" size="tiny" type="success">自动合集</n-tag>
                  <n-tag v-if="lib.hidden" size="tiny" type="warning">隐藏</n-tag>
                  <n-tag v-if="lib.show_in_my_media === false" size="tiny" type="warning">不显示:我的媒体库</n-tag>
                  <n-tag v-if="lib.show_in_resume === false" size="tiny" type="warning">不显示:继续观看</n-tag>
                  <n-tag v-if="lib.show_in_next_up === false" size="tiny" type="warning">不显示:接下来观看</n-tag>
                  <n-tag v-if="lib.show_in_sidebar === false" size="tiny" type="warning">不显示:侧边栏</n-tag>
                  <n-tag v-if="lib.show_in_latest === false" size="tiny" type="warning">不显示:最近添加</n-tag>
                  <n-tag v-if="lib.scanning" size="tiny" type="success">扫描中</n-tag>
                </div>
                <div class="text-xs text-ink-muted mt-1 break-all">
                  路径：{{ (lib.paths || []).join(' ; ') }} · {{ lib.item_count }} 项 · 状态：{{ lib.scanning ? '扫描中' : lib.status }}
                </div>
              </div>
            </div>
            <div class="flex flex-wrap items-center gap-1.5 max-w-full lg:justify-end">
              <n-button size="small" secondary @click="generateLibCover(lib.id)">拼贴封面</n-button>
              <n-button size="small" secondary @click="triggerCoverUpload(lib.id)">传封面</n-button>
              <n-button size="small" secondary @click="libModalRef?.openEdit(lib)">编辑</n-button>
              <n-button v-if="lib.kind !== 'boxsets'" size="small" secondary @click="consolidateLibrary(lib.id)">合并整理</n-button>
              <n-button size="small" secondary @click="probeLibrary(lib.id)">探测</n-button>
              <n-button
                v-if="lib.kind !== 'boxsets' && libHasDynamicCoverFetcher(lib)"
                size="small"
                secondary
                @click="extractLibraryCovers(lib.id)"
              >提取封面</n-button>
              <n-button
                v-if="lib.kind !== 'boxsets' && libHasRemoteFetcher(lib)"
                size="small"
                type="info"
                secondary
                @click="scrapeLibrary(lib.id)"
              >刮削</n-button>
              <n-button size="small" type="primary" @click="scanLibrary(lib.id)">扫描</n-button>
              <n-button size="small" type="error" quaternary :aria-label="'删除媒体库 ' + lib.name" @click="deleteLibrary(lib.id)">删除</n-button>
            </div>
            </div>
      </div>

    <input
      ref="coverFileInput"
      type="file"
      accept="image/*"
      class="hidden"
      aria-label="选择媒体库封面图片"
      @change="onCoverFileSelected"
    />
    <LibraryEditModal ref="libModalRef" />
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useMessage } from 'naive-ui'
import IconArrowDown from '~icons/lucide/arrow-down'
import IconArrowUp from '~icons/lucide/arrow-up'
import IconPlus from '~icons/lucide/plus'
import { apiFetch, getToken, invalidateApiCache } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'
import { useAdminData } from '../../../composables/useAdminData'
import {
  formatScheduleLabel,
  libHasDynamicCoverFetcher,
  libHasImageFetcher,
  libHasRemoteFetcher,
} from '../libraryMeta'
import LibraryEditModal from './LibraryEditModal.vue'
import StateBlock from '../../StateBlock.vue'

const message = useMessage()
const { confirmCatastrophic } = useConfirm()
const { libraries, loadLibrariesTab, loadTasks } = useAdminData()

const libModalRef = ref<InstanceType<typeof LibraryEditModal> | null>(null)
const reorderingLibs = ref(false)
const coverFileInput = ref<HTMLInputElement | null>(null)
const uploadingCoverLibId = ref('')

async function moveLibrary(idx: number, delta: number) {
  const target = idx + delta
  if (target < 0 || target >= libraries.value.length || reorderingLibs.value) return
  const arr = [...libraries.value]
  const [moved] = arr.splice(idx, 1)
  arr.splice(target, 0, moved)
  await persistLibraryOrder(arr)
}

async function persistLibraryOrder(nextLibs: any[]) {
  const prev = libraries.value
  libraries.value = nextLibs
  reorderingLibs.value = true
  try {
    await apiFetch('/api/admin/libraries/reorder', {
      method: 'PUT',
      body: JSON.stringify({ library_ids: nextLibs.map((l) => l.id) }),
    })
    invalidateApiCache('/api/web/home')
    invalidateApiCache('/emby/')
    window.dispatchEvent(new CustomEvent('emby-lite:home-settings-updated'))
    message.success('媒体库排序已保存')
  } catch (e: any) {
    libraries.value = prev
    message.error(e.message || '保存排序失败')
  } finally {
    reorderingLibs.value = false
  }
}

async function consolidateLibrary(id: string) {
  try {
    const res = await apiFetch(`/api/admin/libraries/${id}/consolidate`, { method: 'POST' })
    const total = (res?.series_merged || 0) + (res?.seasons_merged || 0) + (res?.movies_merged || 0) + (res?.episodes_merged || 0)
    invalidateApiCache('/api/web/home')
    invalidateApiCache('/emby/')
    if (total > 0) {
      message.success(`合并整理完成：剧集 ${res.series_merged || 0}，季 ${res.seasons_merged || 0}，电影 ${res.movies_merged || 0}，单集 ${res.episodes_merged || 0}`)
    } else {
      message.info('当前媒体库没有可合并的多版本或重复剧集')
    }
    await loadLibrariesTab()
  } catch (e: any) {
    message.error(e.message || '合并整理失败')
  }
}

async function scanLibrary(id: string) {
  await apiFetch(`/api/admin/libraries/${id}/scan`, { method: 'POST' })
  message.success('并发扫描任务已加入队列')
  await loadTasks()
}

async function probeLibrary(id: string) {
  await apiFetch(`/api/admin/libraries/${id}/probe?include_strm=true`, { method: 'POST' })
  message.success('媒体探测任务已加入队列')
  await loadTasks()
}

async function scrapeLibrary(id: string) {
  await apiFetch(`/api/admin/libraries/${id}/scrape`, { method: 'POST' })
  message.success('刮削任务已加入队列')
  await loadTasks()
}

async function extractLibraryCovers(id: string) {
  try {
    await apiFetch(`/api/admin/libraries/${id}/covers/extract`, { method: 'POST' })
    message.success('无封面影片提取任务已加入队列')
    await loadTasks()
  } catch (e: any) {
    message.error(e.message || '提取封面任务入队失败')
  }
}

async function deleteLibrary(id: string) {
  const lib = libraries.value.find((l) => l.id === id)
  const ok = await confirmCatastrophic({
    title: '删除媒体库',
    content: `将删除媒体库「${lib?.name || id}」及其下全部条目记录。此操作不可撤销，磁盘上的媒体文件不会被删除，但库内元数据、观看记录与排序会一并丢失。`,
    positiveText: '确认删除媒体库',
  })
  if (!ok) return
  await apiFetch(`/api/admin/libraries/${id}`, { method: 'DELETE' })
  invalidateApiCache('/api/web/home')
  invalidateApiCache('/emby/')
  message.success('已删除媒体库')
  await loadLibrariesTab()
}

async function generateLibCover(id: string) {
  const res = await apiFetch(`/api/admin/libraries/${id}/cover/generate`, { method: 'POST' })
  invalidateApiCache('/api/web/home')
  invalidateApiCache('/emby/')
  message.success(`拼贴封面已生成（使用了 ${res.poster_count ?? 0} 张海报）`)
  await loadLibrariesTab()
}

function triggerCoverUpload(id: string) {
  uploadingCoverLibId.value = id
  coverFileInput.value?.click()
}

async function onCoverFileSelected(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file || !uploadingCoverLibId.value) return
  const fd = new FormData()
  fd.append('file', file)
  try {
    const res = await fetch(`/api/admin/libraries/${uploadingCoverLibId.value}/cover`, {
      method: 'POST',
      headers: { 'X-Emby-Token': getToken() },
      body: fd,
    })
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    invalidateApiCache('/api/web/home')
    message.success('自定义封面上传成功')
    await loadLibrariesTab()
  } catch (err: any) {
    message.error(err.message || '封面上传失败')
  } finally {
    input.value = ''
  }
}
</script>
