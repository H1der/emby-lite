<template>
  <div class="ambient-canvas flex min-h-screen">
    <!-- Sidebar: icon rail on tablets (768-1023), full width from lg up -->
    <aside
      class="hidden md:flex flex-col sticky top-0 h-screen z-30 bg-[var(--surface)] border-r border-[var(--border)] shrink-0 overflow-hidden transition-[width] duration-200"
      :class="railMode ? 'w-[64px]' : 'w-[236px]'"
    >
      <!-- Brand -->
      <div class="h-14 px-3 flex items-center justify-between border-b border-[var(--border)] shrink-0">
        <router-link
          to="/"
          class="flex items-center gap-2.5 min-w-0"
          :aria-label="'返回首页 ' + auth.serverName"
        >
          <span
            class="w-8 h-8 rounded-lg accent-gradient flex items-center justify-center text-white font-bold text-sm shrink-0"
            aria-hidden="true"
          >
            E
          </span>
          <span v-if="!railMode" class="min-w-0">
            <span class="block font-semibold text-sm text-ink truncate leading-tight">{{ auth.serverName }}</span>
            <span class="block text-[11px] text-ink-muted truncate">{{ isAdminRoute ? '管理控制台' : '直连影视库' }}</span>
          </span>
        </router-link>
        <button
          v-if="!railMode"
          type="button"
          class="w-7 h-7 rounded-md flex items-center justify-center text-ink-muted hover:text-ink hover:bg-[var(--surface-hover)] transition shrink-0"
          aria-label="收起侧边栏"
          title="收起侧边栏"
          @click="themeStore.toggleSidebar()"
        >
          <i-lucide-chevrons-left class="w-4 h-4" aria-hidden="true" />
        </button>
      </div>

      <!-- Navigation: context-switched between Admin Console 2-level nav and Media Library nav -->
      <nav
        class="flex-1 overflow-y-auto px-2 py-3 space-y-4"
        :aria-label="isAdminRoute ? '管理控制台导航' : '主导航'"
      >
        <AdminSidebarNav v-if="isAdminRoute && auth.isAdmin" :rail-mode="railMode" />
        <template v-else>
          <ul class="space-y-0.5">
            <li>
              <router-link
                to="/"
                class="nav-item"
                :class="{ 'nav-item-active': route.name === 'home' }"
                :title="railMode ? '首页发现' : undefined"
                :aria-current="route.name === 'home' ? 'page' : undefined"
              >
                <i-lucide-house class="nav-icon" aria-hidden="true" />
                <span v-if="!railMode" class="truncate">首页发现</span>
              </router-link>
            </li>
            <li>
              <router-link
                :to="{ name: 'library', params: { id: 'all' } }"
                class="nav-item"
                :class="{ 'nav-item-active': isAllLibrary }"
                :title="railMode ? '全部影视' : undefined"
                :aria-current="isAllLibrary ? 'page' : undefined"
              >
                <i-lucide-film class="nav-icon" aria-hidden="true" />
                <span v-if="!railMode" class="truncate">全部影视</span>
              </router-link>
            </li>
            <li>
              <router-link
                :to="{ name: 'library', params: { id: 'all' }, query: { fav: '1' } }"
                class="nav-item"
                :class="{ 'nav-item-active': isFavorites }"
                :title="railMode ? '我的收藏' : undefined"
                :aria-current="isFavorites ? 'page' : undefined"
              >
                <i-lucide-heart class="nav-icon" aria-hidden="true" />
                <span v-if="!railMode" class="truncate">我的收藏</span>
              </router-link>
            </li>
          </ul>

          <!-- Media libraries -->
          <div v-if="libraries.length > 0">
            <p v-if="!railMode" class="px-2 pb-1 text-[11px] font-semibold uppercase tracking-wide text-ink-muted">
              媒体库
            </p>
            <hr v-else class="border-[var(--border)] mx-1 my-2" />
            <ul class="space-y-0.5">
              <li v-for="lib in libraries" :key="lib.Id">
                <router-link
                  :to="{ name: 'library', params: { id: lib.Id } }"
                  class="nav-item"
                  :class="{ 'nav-item-active': isLibrary(lib.Id) }"
                  :title="railMode ? lib.Name : undefined"
                  :aria-current="isLibrary(lib.Id) ? 'page' : undefined"
                >
                  <component :is="libraryIcon(lib)" class="nav-icon" aria-hidden="true" />
                  <span v-if="!railMode" class="truncate">{{ lib.Name }}</span>
                </router-link>
              </li>
            </ul>
          </div>

          <!-- Admin -->
          <div v-if="auth.isAdmin">
            <p v-if="!railMode" class="px-2 pb-1 text-[11px] font-semibold uppercase tracking-wide text-ink-muted">
              管理入口
            </p>
            <hr v-else class="border-[var(--border)] mx-1 my-2" />
            <ul class="space-y-0.5">
              <li>
                <router-link
                  to="/admin/overview"
                  class="nav-item"
                  :class="{ 'nav-item-active': isAdminRoute }"
                  :title="railMode ? '管理控制台' : undefined"
                  :aria-current="isAdminRoute ? 'page' : undefined"
                >
                  <i-lucide-settings class="nav-icon" aria-hidden="true" />
                  <span v-if="!railMode" class="truncate">管理控制台</span>
                </router-link>
              </li>
            </ul>
          </div>
        </template>
      </nav>

      <!-- Footer -->
      <div class="border-t border-[var(--border)] p-2 shrink-0">
        <button
          v-if="railMode"
          type="button"
          class="w-full h-9 rounded-md flex items-center justify-center text-ink-muted hover:text-ink hover:bg-[var(--surface-hover)] transition"
          aria-label="展开侧边栏"
          title="展开侧边栏"
          @click="themeStore.toggleSidebar()"
        >
          <i-lucide-chevrons-right class="w-4 h-4" aria-hidden="true" />
        </button>
        <div v-else class="flex items-center justify-between gap-2 px-1">
          <span class="text-xs text-ink-muted truncate" :title="auth.user?.Name">{{ auth.user?.Name }}</span>
          <button
            type="button"
            class="text-xs px-2 py-1 rounded-md text-ink-muted hover:text-[var(--text-primary)] hover:bg-[var(--surface-hover)] transition"
            @click="handleLogout"
          >
            退出
          </button>
        </div>
      </div>
    </aside>

    <!-- Main column -->
    <div class="flex-1 min-w-0 flex flex-col">
      <header class="sticky top-0 z-20 bg-[var(--surface)] border-b border-[var(--border)]">
        <div class="w-full max-w-[2560px] mx-auto h-14 px-3 sm:px-5 lg:px-6 flex items-center gap-3">
          <!-- Mobile: menu only. The server name lives in the drawer title so the
               search field keeps a usable width on 360-430px screens. -->
          <button
            type="button"
            class="md:hidden w-9 h-9 rounded-md flex items-center justify-center text-ink-secondary hover:bg-[var(--surface-hover)] transition shrink-0"
            :aria-label="isAdminRoute ? '打开管理菜单' : '打开媒体库菜单'"
            @click="mobileDrawerOpen = true"
          >
            <i-lucide-menu class="w-5 h-5" aria-hidden="true" />
          </button>

          <!-- Search trigger -->
          <button
            type="button"
            class="flex-1 max-w-md h-9 px-3 rounded-md flex items-center justify-between gap-2 text-sm text-ink-muted bg-[var(--surface-sunken)] border border-[var(--border)] hover:border-[var(--border-strong)] transition"
            aria-label="打开搜索（快捷键 Ctrl K）"
            @click="searchModalOpen = true"
          >
            <span class="flex items-center gap-2 truncate">
              <i-lucide-search class="w-4 h-4 shrink-0" aria-hidden="true" />
              <span class="truncate">搜索电影、剧集、拼音首字母…</span>
            </span>
            <kbd
              class="hidden sm:inline-flex items-center px-1.5 py-0.5 rounded border border-[var(--border)] text-[10px] font-mono text-ink-muted shrink-0"
            >
              Ctrl K
            </kbd>
          </button>

          <!-- Right actions -->
          <div class="flex items-center gap-1.5 shrink-0 ml-auto">
            <!-- Live task capsule (background was a dead Tailwind class before) -->
            <router-link
              v-if="auth.isAdmin && activeTask"
              to="/admin/ops/tasks"
              class="hidden sm:flex items-center gap-2 px-2.5 py-1.5 rounded-md text-xs font-medium max-w-[260px] transition"
              style="background: var(--accent-soft); border: 1px solid var(--accent); color: var(--accent)"
            >
              <span class="w-1.5 h-1.5 rounded-full shrink-0 animate-pulse" style="background: var(--accent)" aria-hidden="true"></span>
              <span class="truncate">{{ formatActiveTaskLabel(activeTask) }}</span>
              <span v-if="activeTask.total > 0" class="font-mono shrink-0">
                {{ Math.min(100, Math.round((activeTask.progress / activeTask.total) * 100)) }}%
              </span>
            </router-link>

            <!-- Theme: three-state dropdown -->
            <n-dropdown
              trigger="click"
              :options="themeOptions"
              :value="themeStore.mode"
              placement="bottom-end"
              @select="themeStore.setMode"
            >
              <button
                type="button"
                class="w-9 h-9 rounded-md flex items-center justify-center text-ink-secondary hover:bg-[var(--surface-hover)] transition"
                :aria-label="'主题：' + themeLabel"
                :title="'主题：' + themeLabel"
              >
                <i-lucide-sun v-if="themeStore.mode === 'light'" class="w-4 h-4" aria-hidden="true" />
                <i-lucide-moon v-else-if="themeStore.mode === 'dark'" class="w-4 h-4" aria-hidden="true" />
                <i-lucide-monitor v-else class="w-4 h-4" aria-hidden="true" />
              </button>
            </n-dropdown>

            <!-- User -->
            <div class="hidden sm:flex items-center gap-2 pl-1.5 pr-1 py-1 rounded-md border border-[var(--border)]">
              <span
                class="w-6 h-6 rounded accent-gradient text-white text-xs font-bold flex items-center justify-center shrink-0"
                aria-hidden="true"
              >
                {{ (auth.user?.Name || 'U').slice(0, 1).toUpperCase() }}
              </span>
              <span class="text-xs font-medium text-ink max-w-[96px] truncate">{{ auth.user?.Name }}</span>
              <button
                type="button"
                class="text-[11px] px-1.5 py-0.5 rounded text-ink-muted hover:text-[var(--text-primary)] hover:bg-[var(--surface-hover)] transition"
                @click="handleLogout"
              >
                退出
              </button>
            </div>
          </div>
        </div>
      </header>

      <!-- Content. Media walls get the full 2560px; admin runs its own flat canvas. -->
      <main
        class="flex-1 w-full mx-auto"
        :class="
          isAdminRoute
            ? ''
            : 'max-w-[2560px] px-3 sm:px-5 lg:px-6 pt-4 pb-[calc(4.5rem+env(safe-area-inset-bottom))] md:pb-8'
        "
      >
        <router-view v-slot="{ Component }">
          <transition name="fade-slide" mode="out-in">
            <component :is="Component" />
          </transition>
        </router-view>
      </main>
    </div>

    <!-- Mobile bottom tab bar -->
    <nav
      class="md:hidden fixed bottom-0 inset-x-0 z-30 bg-[var(--surface)] border-t border-[var(--border)] px-1 pb-[env(safe-area-inset-bottom)]"
      aria-label="底部导航"
    >
      <ul class="flex items-stretch justify-around">
        <li v-for="tab in mobileTabs" :key="tab.key" class="flex-1">
          <router-link
            :to="tab.to"
            class="mobile-tab"
            :class="{ 'mobile-tab-active': tab.active }"
            :aria-current="tab.active ? 'page' : undefined"
          >
            <component :is="tab.icon" class="w-5 h-5" aria-hidden="true" />
            <span>{{ tab.label }}</span>
          </router-link>
        </li>
      </ul>
    </nav>

    <!-- Mobile drawer: switches to 2-level admin menu when inside /admin -->
    <n-drawer v-model:show="mobileDrawerOpen" placement="left" :width="272">
      <n-drawer-content :title="isAdminRoute ? '管理控制台' : auth.serverName" closable>
        <AdminSidebarNav
          v-if="isAdminRoute && auth.isAdmin"
          :rail-mode="false"
          @navigate="mobileDrawerOpen = false"
        />
        <template v-else>
          <p class="text-[11px] font-semibold uppercase tracking-wide text-ink-muted mb-2">我的媒体库</p>
          <ul class="space-y-0.5">
            <li v-for="lib in libraries" :key="lib.Id">
              <router-link
                :to="{ name: 'library', params: { id: lib.Id } }"
                class="nav-item"
                @click="mobileDrawerOpen = false"
              >
                <component :is="libraryIcon(lib)" class="nav-icon" aria-hidden="true" />
                <span class="truncate">{{ lib.Name }}</span>
              </router-link>
            </li>
          </ul>
        </template>
        <template #footer>
          <div class="flex items-center justify-between w-full">
            <span class="text-xs text-ink-secondary">{{ auth.user?.Name }}</span>
            <button type="button" class="text-xs font-medium text-ink-muted hover:text-ink" @click="handleLogout">
              退出登录
            </button>
          </div>
        </template>
      </n-drawer-content>
    </n-drawer>

    <CommandSearchModal v-model:show="searchModalOpen" />
  </div>
</template>

<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NDropdown, NDrawer, NDrawerContent } from 'naive-ui'
import { useMediaQuery } from '@vueuse/core'
import IconLibrary from '~icons/lucide/library'
import IconClapperboard from '~icons/lucide/clapperboard'
import IconSparkles from '~icons/lucide/sparkles'
import IconTv from '~icons/lucide/tv'
import IconFolder from '~icons/lucide/folder'
import IconFilm from '~icons/lucide/film'
import IconHeart from '~icons/lucide/heart'
import IconHouse from '~icons/lucide/house'
import IconMonitor from '~icons/lucide/monitor'
import IconMoon from '~icons/lucide/moon'
import IconSettings from '~icons/lucide/settings'
import IconSun from '~icons/lucide/sun'
import { apiFetchCached, getToken, invalidateApiCache } from '../api/client'
import { useAuthStore } from '../stores/auth'
import { useThemeStore } from '../stores/theme'
import CommandSearchModal from '../components/CommandSearchModal.vue'
import AdminSidebarNav from '../components/admin/AdminSidebarNav.vue'

const auth = useAuthStore()
const themeStore = useThemeStore()
const route = useRoute()
const router = useRouter()

const libraries = ref<any[]>([])
const searchModalOpen = ref(false)
const mobileDrawerOpen = ref(false)
const activeTask = ref<any>(null)
let sse: EventSource | null = null

// Tablets get an icon rail; only lg+ gets the full sidebar (fixes the 768-1023
// dead zone where a 240px sidebar squeezed the poster grid to ~118px).
const isDesktop = useMediaQuery('(min-width: 1024px)')
const railMode = computed(() => themeStore.sidebarCollapsed || !isDesktop.value)

const isAdminRoute = computed(() => route.matched.some((r) => Boolean(r.meta?.admin)))
const isAllLibrary = computed(
  () => route.name === 'library' && route.params.id === 'all' && !route.query.fav,
)
const isFavorites = computed(() => route.name === 'library' && route.query.fav === '1')

function isLibrary(id: string) {
  return route.name === 'library' && route.params.id === id
}

const themeLabel = computed(() =>
  themeStore.mode === 'auto' ? '跟随系统' : themeStore.mode === 'dark' ? '深色' : '浅色',
)

const themeOptions = computed(() => [
  { key: 'light', label: '浅色', icon: () => h(IconSun, { size: 16 }) },
  { key: 'dark', label: '深色', icon: () => h(IconMoon, { size: 16 }) },
  { key: 'auto', label: '跟随系统', icon: () => h(IconMonitor, { size: 16 }) },
])

const mobileTabs = computed(() => [
  { key: 'home', label: '首页', icon: IconHouse, to: { name: 'home' }, active: route.name === 'home' },
  {
    key: 'library',
    label: '片库',
    icon: IconFilm,
    to: { name: 'library', params: { id: 'all' } },
    active: route.name === 'library' && !route.query.fav,
  },
  {
    key: 'favorites',
    label: '收藏',
    icon: IconHeart,
    to: { name: 'library', params: { id: 'all' }, query: { fav: '1' } },
    active: route.query.fav === '1',
  },
  ...(auth.isAdmin
    ? [
        {
          key: 'admin',
          label: '管理',
          icon: IconSettings,
          to: '/admin/overview',
          active: isAdminRoute.value,
        },
      ]
    : []),
])

function libraryIcon(lib: any) {
  if (String(lib.Id || '').startsWith('vlib-')) return IconSparkles
  if (lib.CollectionType === 'movies') return IconClapperboard
  if (lib.CollectionType === 'tvshows') return IconTv
  if (lib.CollectionType === 'boxsets') return IconLibrary
  return IconFolder
}

function formatActiveTaskLabel(t: any): string {
  const msg = String(t?.message || '后台任务执行中')
  const libName = String(t?.library_name || '').trim()
  if (libName && !msg.includes(libName)) return `[${libName}] ${msg}`
  return msg
}

async function loadLibraries(force = false) {
  const uid = auth.user?.Id
  if (!uid) return
  try {
    const res = await apiFetchCached(`/emby/Users/${uid}/Views?IncludeHidden=true`, {
      ttlMs: 30000,
      force,
      onUpdate: (fresh: any) => {
        libraries.value = fresh?.Items || []
      },
    })
    libraries.value = (res as any)?.Items || []
  } catch {
    // sidebar library list is non-critical
  }
}

function onHomeSettingsUpdated() {
  loadLibraries(true)
}

function connectGlobalSSE() {
  if (!auth.isAdmin) return
  const token = getToken()
  if (!token) return
  sse = new EventSource(`/api/admin/tasks/events?api_key=${encodeURIComponent(token)}`)
  sse.addEventListener('task', (e: MessageEvent) => {
    try {
      const ev = JSON.parse(e.data)
      if (!ev?.task) return
      if (ev.task.status === 'running' || ev.task.status === 'pending') {
        activeTask.value = ev.task
      } else if (activeTask.value?.id === ev.task.id) {
        activeTask.value = null
        invalidateApiCache('/api/web/home')
        invalidateApiCache('/emby/')
        loadLibraries()
      }
    } catch {
      // ignore malformed event
    }
  })
}

function onKeyDown(e: KeyboardEvent) {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault()
    searchModalOpen.value = !searchModalOpen.value
  }
}

async function handleLogout() {
  invalidateApiCache()
  await auth.logout()
  router.push({ name: 'login' })
}

onMounted(() => {
  loadLibraries()
  connectGlobalSSE()
  window.addEventListener('keydown', onKeyDown)
  window.addEventListener('emby-lite:home-settings-updated', onHomeSettingsUpdated)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeyDown)
  window.removeEventListener('emby-lite:home-settings-updated', onHomeSettingsUpdated)
  sse?.close()
})
</script>

<style scoped>
.nav-item {
  display: flex;
  align-items: center;
  gap: 0.625rem;
  padding: 0.5rem 0.625rem;
  border-radius: 0.5rem;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-secondary);
  transition: background-color 0.15s ease, color 0.15s ease;
  min-height: 36px;
}
.nav-item:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}
.nav-item-active {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}
.nav-icon {
  width: 18px;
  height: 18px;
  flex-shrink: 0;
}
.mobile-tab {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 2px;
  padding: 0.4rem 0.25rem;
  font-size: 10px;
  font-weight: 500;
  color: var(--text-muted);
  transition: color 0.15s ease;
  min-height: 48px;
}
.mobile-tab-active {
  color: var(--accent);
}

.fade-slide-enter-active,
.fade-slide-leave-active {
  transition: opacity 0.16s ease, transform 0.16s ease;
}
.fade-slide-enter-from {
  opacity: 0;
  transform: translateY(6px);
}
.fade-slide-leave-to {
  opacity: 0;
}
@media (prefers-reduced-motion: reduce) {
  .fade-slide-enter-active,
  .fade-slide-leave-active {
    transition: none;
  }
}
</style>
