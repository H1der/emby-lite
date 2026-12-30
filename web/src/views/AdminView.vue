<template>
  <div class="admin-canvas">
    <!-- Flat contextual admin header: shares .admin-container with the body -->
    <header class="admin-header">
      <div class="admin-container flex flex-wrap items-end justify-between gap-4">
        <div class="min-w-0">
          <nav aria-label="后台位置" class="flex items-center gap-1.5 text-xs text-ink-muted mb-1">
            <span>管理控制台</span>
            <template v-if="pluginDetailId">
              <span aria-hidden="true">/</span>
              <span>插件管理</span>
              <span aria-hidden="true">/</span>
              <span class="text-ink-secondary font-medium">{{ pluginDetailName }}</span>
            </template>
            <template v-else>
              <template v-if="!activeSection.isDirect">
                <span aria-hidden="true">/</span>
                <span>{{ activeSection.group.label }}</span>
              </template>
              <span aria-hidden="true">/</span>
              <span class="text-ink-secondary font-medium">{{ activeSection.item.label }}</span>
            </template>
          </nav>
          <h1 class="text-xl sm:text-2xl font-bold text-ink tracking-tight">{{ headerTitle }}</h1>
          <p class="text-xs text-ink-muted mt-0.5">{{ headerDescription }}</p>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <n-button size="small" secondary @click="refreshActiveSection">刷新当前页</n-button>
          <n-button size="small" type="primary" @click="scanAll">
            <template #icon><IconZap class="w-4 h-4" aria-hidden="true" /></template>
            扫描全部媒体库
          </n-button>
        </div>
      </div>
    </header>

    <!--
      Nested admin section route renders inside this persistent shell so
      provideAdminData(), lazy-load tracking, and the SSE stream stay alive
      across sub-page switches and tear down cleanly when leaving /admin.
    -->
    <div class="admin-body">
      <div class="admin-container">
        <router-view v-slot="{ Component }">
          <component :is="Component" ref="activePanelRef" />
        </router-view>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useMessage } from 'naive-ui'
import IconZap from '~icons/lucide/zap'
import { apiFetch, getToken, invalidateApiCache } from '../api/client'
import { provideAdminData } from '../composables/useAdminData'
import { findAdminSection, type AdminSectionKey } from '../components/admin/adminMenu'
import { useAdminUiStore } from '../stores/adminUi'
import { useAdminPluginsStore } from '../stores/adminPlugins'

const message = useMessage()
const route = useRoute()
const adminUi = useAdminUiStore()
const adminPlugins = useAdminPluginsStore()

const adminData = provideAdminData()
const {
  libraries,
  tasks,
  matchQueue,
  runningTaskCount,
  sseConnected,
  loadLibrariesTab,
  loadTasks,
  loadDashboardTab,
} = adminData

const activeSection = computed(() => findAdminSection(route.meta.adminSection))
const activeSectionKey = computed<AdminSectionKey>(() => activeSection.value.item.key)

const pluginDetailId = computed(() =>
  route.name === 'admin-plugin-detail' ? String(route.params.id || '') : '',
)
const pluginDetailInfo = computed(() =>
  pluginDetailId.value ? adminPlugins.findPlugin(pluginDetailId.value) : undefined,
)
const pluginDetailName = computed(
  () => pluginDetailInfo.value?.name || pluginDetailId.value || '插件配置',
)
const headerTitle = computed(() =>
  pluginDetailId.value ? pluginDetailName.value : activeSection.value.item.label,
)
const headerDescription = computed(() =>
  pluginDetailId.value
    ? pluginDetailInfo.value?.description || '插件配置'
    : activeSection.value.item.description,
)
const loadedSections = reactive<Record<string, boolean>>({})
const activePanelRef = ref<any>(null)
let evtSource: EventSource | null = null

// Keep sidebar badges in sync with live admin data.
watch(
  () => matchQueue.value.length,
  (n) => adminUi.setMatchQueueCount(n),
  { immediate: true },
)
watch(
  runningTaskCount,
  (n) => adminUi.setRunningTaskCount(n),
  { immediate: true },
)

async function ensureSectionLoaded(sectionKey: AdminSectionKey, force = false) {
  if (!force && loadedSections[sectionKey]) return
  loadedSections[sectionKey] = true

  switch (sectionKey) {
    case 'overview':
      await loadDashboardTab()
      break
    case 'media-libraries':
      await loadLibrariesTab()
      break
    case 'media-virtual':
    case 'playback-intro':
    case 'access-groups':
      if (!libraries.value.length) await loadLibrariesTab()
      if (force) await activePanelRef.value?.load?.()
      break
    case 'media-metadata':
      await adminData.loadScraperTab()
      if (force) await activePanelRef.value?.load?.()
      break
    case 'plugins':
      if (force) await activePanelRef.value?.load?.(true)
      break
    case 'media-files':
    case 'access-sessions':
    case 'access-api-keys':
    case 'ops-logs':
    case 'ops-backup':
    case 'ops-migration':
    case 'settings-network':
      if (force) await activePanelRef.value?.load?.()
      break
    case 'access-users':
      await adminData.loadUsersTab()
      break
    case 'ops-tasks':
      await loadTasks()
      break
    case 'settings-general':
      await adminData.loadSettingsTab()
      break
    case 'settings-notifications':
      if (!libraries.value.length) await loadLibrariesTab()
      if (force) await activePanelRef.value?.loadAll?.()
      break
  }
}

async function refreshActiveSection() {
  try {
    await ensureSectionLoaded(activeSectionKey.value, true)
    message.success('已刷新')
  } catch (e: any) {
    message.error(e?.message || '刷新失败')
  }
}

async function scanAll() {
  await apiFetch('/api/admin/scan-all', { method: 'POST' })
  message.success('全库并发扫描任务已加入队列')
  await loadTasks()
}

async function warmSidebarBadges() {
  try {
    const [tasksRes, queueRes] = await Promise.all([
      loadedSections['ops-tasks'] ? Promise.resolve(null) : apiFetch('/api/admin/tasks').catch(() => null),
      loadedSections['media-metadata']
        ? Promise.resolve(null)
        : apiFetch('/api/admin/scraper/queue?status=pending').catch(() => null),
    ])
    if (tasksRes?.items) tasks.value = tasksRes.items
    if (queueRes?.items) matchQueue.value = queueRes.items
  } catch {
    // non-critical sidebar badge warmup
  }
}

function connectSSE() {
  const token = getToken()
  if (!token) return
  evtSource = new EventSource(`/api/admin/tasks/events?api_key=${encodeURIComponent(token)}`)
  evtSource.addEventListener('connected', () => {
    sseConnected.value = true
  })
  evtSource.addEventListener('task', (e: MessageEvent) => {
    try {
      const ev = JSON.parse(e.data)
      if (!ev?.task?.id) return
      const idx = tasks.value.findIndex((t) => t.id === ev.task.id)
      if (idx >= 0) {
        tasks.value[idx] = ev.task
      } else {
        tasks.value.unshift(ev.task)
      }
      if (ev.event === 'completed' || ev.event === 'failed') {
        invalidateApiCache('/api/web/home')
        invalidateApiCache('/emby/')
        if (activeSectionKey.value === 'overview') loadDashboardTab()
        if (activeSectionKey.value === 'media-libraries') loadLibrariesTab()
      }
    } catch {
      // ignore malformed frame
    }
  })
  evtSource.onerror = () => {
    sseConnected.value = false
  }
}

watch(
  activeSectionKey,
  (key) => {
    ensureSectionLoaded(key)
  },
)

onMounted(() => {
  void adminPlugins.refresh().catch(() => {
    // List/detail panels surface load failures with their own retry UI.
  })
  ensureSectionLoaded(activeSectionKey.value)
  warmSidebarBadges()
  connectSSE()
})

onBeforeUnmount(() => {
  adminUi.reset()
  if (evtSource) {
    evtSource.close()
    evtSource = null
  }
})
</script>
