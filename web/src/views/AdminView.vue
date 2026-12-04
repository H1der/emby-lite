<template>
  <div class="space-y-6">
    <!-- Admin header -->
    <div class="glass-panel rounded-xl p-4 sm:p-5 flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl sm:text-2xl font-bold text-ink tracking-tight">管理控制台</h1>
        <p class="text-xs text-ink-muted mt-0.5">媒体库调度、并发扫描引擎、权限治理与系统运维</p>
      </div>
      <div class="flex items-center gap-2">
        <n-button size="small" secondary @click="refreshActiveTab">刷新当前页</n-button>
        <n-button size="small" type="primary" @click="scanAll">
          <template #icon><IconZap class="w-4 h-4" aria-hidden="true" /></template>
          扫描全部媒体库
        </n-button>
      </div>
    </div>

    <!-- Tab navigation: horizontal scroll on mobile, clean bar on desktop -->
    <div class="relative">
      <div
        ref="tabStripRef"
        class="flex items-center gap-1.5 overflow-x-auto pb-1 scrollbar-none"
        role="tablist"
        aria-label="管理控制台页签"
        @scroll.passive="updateScrollHint"
      >
        <button
          v-for="tab in tabs"
          :id="'admin-tab-' + tab.key"
          :key="tab.key"
          :ref="(el) => setTabRef(tab.key, el)"
          type="button"
          role="tab"
          :aria-selected="activeTab === tab.key"
          :aria-controls="activeTab === tab.key ? 'admin-panel-' + tab.key : undefined"
          :tabindex="activeTab === tab.key ? 0 : -1"
          class="px-3 py-2 rounded-lg text-xs sm:text-sm font-semibold whitespace-nowrap transition flex items-center gap-1.5 shrink-0"
          :class="
            activeTab === tab.key
              ? 'accent-gradient text-white'
              : 'glass-pill text-ink-secondary hover:text-[var(--accent)]'
          "
          @click="selectTab(tab.key)"
          @keydown="onTabKeydown($event, tab.key)"
        >
          <component :is="tab.icon" class="w-4 h-4 shrink-0" aria-hidden="true" />
          <span>{{ tab.label }}</span>
          <span
            v-if="tab.key === 'scraper' && matchQueue.length > 0"
            class="px-1.5 py-0.5 rounded-full text-[10px] bg-[var(--accent)] text-white font-bold"
            :aria-label="matchQueue.length + ' 个待人工匹配条目'"
          >
            {{ matchQueue.length }}
          </span>
          <span
            v-if="tab.key === 'tasks' && runningTaskCount > 0"
            class="w-2 h-2 rounded-full bg-[var(--accent)] animate-pulse"
            aria-hidden="true"
          ></span>
        </button>
      </div>

      <!-- Mobile affordance: the strip scrolls sideways, so hint it. -->
      <!-- The strip can overflow at any width (12 tabs), so the fade cues are
           shown everywhere, not just on phones. -->
      <div
        v-if="scrollHint.left"
        class="pointer-events-none absolute inset-y-0 left-0 w-10 flex items-center"
        style="background: linear-gradient(to right, var(--bg-canvas), transparent)"
        aria-hidden="true"
      >
        <span class="text-ink-muted text-sm">‹</span>
      </div>
      <div
        v-if="scrollHint.right"
        class="pointer-events-none absolute inset-y-0 right-0 w-10 flex items-center justify-end"
        style="background: linear-gradient(to left, var(--bg-canvas), transparent)"
        aria-hidden="true"
      >
        <span class="text-ink-muted text-sm">›</span>
      </div>
      <p v-if="scrollHint.right" class="text-[11px] text-ink-muted mt-1">← 左右滑动查看更多页签 →</p>
    </div>

    <!--
      Only the active tab is mounted, and only after its loader resolved, which
      keeps the original lazy-loading contract. Panels that need a forced reload
      expose load() / loadConfig() / loadAll(); because just one panel is mounted
      at a time a single ref is enough.
    -->
    <div
      :id="'admin-panel-' + activeTab"
      role="tabpanel"
      :aria-labelledby="'admin-tab-' + activeTab"
      tabindex="0"
    >
      <component :is="activePanel" ref="activePanelRef" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useMessage } from 'naive-ui'
import { apiFetch, getToken, invalidateApiCache } from '../api/client'
import IconBell from '~icons/lucide/bell'
import IconClapperboard from '~icons/lucide/clapperboard'
import IconFolder from '~icons/lucide/folder'
import IconLayoutDashboard from '~icons/lucide/layout-dashboard'
import IconPalette from '~icons/lucide/palette'
import IconRocket from '~icons/lucide/rocket'
import IconSearchCheck from '~icons/lucide/search-check'
import IconSettings from '~icons/lucide/settings'
import IconSparkles from '~icons/lucide/sparkles'
import IconUsers from '~icons/lucide/users'
import IconWrench from '~icons/lucide/wrench'
import IconZap from '~icons/lucide/zap'
import { provideAdminData } from '../composables/useAdminData'
import DashboardTab from '../components/admin/tabs/DashboardTab.vue'
import LibrariesTab from '../components/admin/tabs/LibrariesTab.vue'
import VirtualTab from '../components/admin/tabs/VirtualTab.vue'
import EnhanceTab from '../components/admin/tabs/EnhanceTab.vue'
import ScraperTab from '../components/admin/tabs/ScraperTab.vue'
import TasksTab from '../components/admin/tabs/TasksTab.vue'
import UsersTab from '../components/admin/tabs/UsersTab.vue'
import FilesTab from '../components/admin/tabs/FilesTab.vue'
import WebhooksTab from '../components/admin/tabs/WebhooksTab.vue'
import OpsTab from '../components/admin/tabs/OpsTab.vue'
import Strm302Tab from '../components/admin/tabs/Strm302Tab.vue'
import SettingsTab from '../components/admin/tabs/SettingsTab.vue'

const tabs = [
  { key: 'dashboard', label: '概览', icon: IconLayoutDashboard, component: DashboardTab },
  { key: 'libraries', label: '媒体库', icon: IconClapperboard, component: LibrariesTab },
  { key: 'virtual', label: '虚拟库与片头', icon: IconSparkles, component: VirtualTab },
  { key: 'enhance', label: '增强体验', icon: IconPalette, component: EnhanceTab },
  { key: 'strm302', label: 'STRM 302', icon: IconRocket, component: Strm302Tab },
  { key: 'scraper', label: 'TMDB 与刮削', icon: IconSearchCheck, component: ScraperTab },
  { key: 'tasks', label: '后台任务', icon: IconZap, component: TasksTab },
  { key: 'users', label: '用户与权限', icon: IconUsers, component: UsersTab },
  { key: 'files', label: '文件管理', icon: IconFolder, component: FilesTab },
  { key: 'webhooks', label: '通知与 Webhook', icon: IconBell, component: WebhooksTab },
  { key: 'ops', label: '运维与迁移', icon: IconWrench, component: OpsTab },
  { key: 'settings', label: '基础设置', icon: IconSettings, component: SettingsTab },
]

const message = useMessage()
const route = useRoute()
const router = useRouter()

const adminData = provideAdminData()
const { libraries, tasks, matchQueue, runningTaskCount, sseConnected, loadLibrariesTab, loadTasks, loadDashboardTab } = adminData

const validTabs = new Set(tabs.map((t) => t.key))
const activeTab = ref(typeof route.query.tab === 'string' && validTabs.has(route.query.tab) ? route.query.tab : 'dashboard')
const loadedTabs = reactive<Record<string, boolean>>({})

const activePanelRef = ref<any>(null)
let evtSource: EventSource | null = null

// --- Tab strip a11y: keep the selected tab in view + expose the overflow hint.
const tabStripRef = ref<HTMLElement | null>(null)
const tabEls = new Map<string, HTMLElement>()
const scrollHint = reactive({ left: false, right: false })

const activePanel = shallowRef(
  tabs.find((t) => t.key === activeTab.value)?.component ?? tabs[0].component,
)

function setTabRef(key: string, el: any) {
  if (el instanceof HTMLElement) tabEls.set(key, el)
  else tabEls.delete(key)
}

function scrollActiveTabIntoView() {
  tabEls.get(activeTab.value)?.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'smooth' })
}

function updateScrollHint() {
  const el = tabStripRef.value
  if (!el) return
  scrollHint.left = el.scrollLeft > 2
  scrollHint.right = el.scrollLeft + el.clientWidth < el.scrollWidth - 2
}

function onTabKeydown(e: KeyboardEvent, key: string) {
  const keys = tabs.map((t) => t.key)
  const idx = keys.indexOf(key)
  let next = -1
  if (e.key === 'ArrowRight') next = (idx + 1) % keys.length
  else if (e.key === 'ArrowLeft') next = (idx - 1 + keys.length) % keys.length
  else if (e.key === 'Home') next = 0
  else if (e.key === 'End') next = keys.length - 1
  if (next < 0) return
  e.preventDefault()
  selectTab(keys[next])
  nextTick(() => tabEls.get(keys[next])?.focus())
}

async function ensureTabLoaded(tabKey: string, force = false) {
  if (!force && loadedTabs[tabKey]) return
  loadedTabs[tabKey] = true
  switch (tabKey) {
    case 'dashboard':
      await loadDashboardTab()
      break
    case 'libraries':
      await loadLibrariesTab()
      break
    case 'virtual':
      if (!libraries.value.length) await loadLibrariesTab()
      break
    case 'enhance':
      if (force) await activePanelRef.value?.load()
      break
    case 'scraper':
      await adminData.loadScraperTab()
      break
    case 'tasks':
      await loadTasks()
      break
    case 'users':
      await adminData.loadUsersTab()
      break
    case 'strm302':
      if (force) await activePanelRef.value?.loadConfig()
      break
    case 'webhooks':
      if (!libraries.value.length) await loadLibrariesTab()
      if (force) await activePanelRef.value?.loadAll()
      break
    case 'settings':
      await adminData.loadSettingsTab()
      break
  }
}

function selectTab(key: string) {
  activeTab.value = key
  activePanel.value = tabs.find((t) => t.key === key)?.component ?? tabs[0].component
  router.replace({ query: { ...route.query, tab: key } })
  ensureTabLoaded(key)
  nextTick(scrollActiveTabIntoView)
}

async function refreshActiveTab() {
  await ensureTabLoaded(activeTab.value, true)
  message.success('已刷新')
}

async function scanAll() {
  await apiFetch('/api/admin/scan-all', { method: 'POST' })
  message.success('全库并发扫描任务已加入队列')
  await loadTasks()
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
        if (activeTab.value === 'dashboard') loadDashboardTab()
        if (activeTab.value === 'libraries') loadLibrariesTab()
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
  () => route.query.tab,
  (t) => {
    if (typeof t === 'string' && validTabs.has(t) && t !== activeTab.value) {
      activeTab.value = t
      activePanel.value = tabs.find((x) => x.key === t)?.component ?? tabs[0].component
      ensureTabLoaded(t)
      nextTick(scrollActiveTabIntoView)
    }
  },
)

onMounted(() => {
  ensureTabLoaded(activeTab.value)
  connectSSE()
  nextTick(() => {
    scrollActiveTabIntoView()
    updateScrollHint()
  })
  window.addEventListener('resize', updateScrollHint)
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', updateScrollHint)
  if (evtSource) {
    evtSource.close()
    evtSource = null
  }
})
</script>