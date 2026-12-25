<template>
  <div class="space-y-3">
    <!-- Exit admin context back to media library -->
    <div>
      <router-link
        to="/"
        class="admin-back-link"
        :class="railMode ? 'justify-center px-0' : ''"
        :title="railMode ? '返回影视库' : undefined"
        aria-label="返回影视库"
        @click="emit('navigate')"
      >
        <IconArrowLeft class="w-4 h-4 shrink-0" aria-hidden="true" />
        <span v-if="!railMode" class="truncate">返回影视库</span>
      </router-link>
    </div>

    <hr v-if="railMode" class="border-[var(--border)] mx-1" />
    <p v-else class="px-2 text-[11px] font-semibold uppercase tracking-wide text-ink-muted">
      管理控制台
    </p>

    <ul class="space-y-1" role="list">
      <li v-for="group in ADMIN_MENU_GROUPS" :key="group.key">
        <!-- Direct 1st-level entry (Overview) -->
        <!-- Plugins group: fixed "插件列表" entry + dynamic enabled-plugin sub-items -->
        <template v-if="group.key === 'plugins'">
          <n-dropdown
            v-if="railMode"
            :trigger="isDesktop ? 'hover' : 'click'"
            placement="right-start"
            :options="buildPluginRailOptions(group)"
            :value="activeMenuKey"
            @select="onRailSelect"
          >
            <button
              type="button"
              class="admin-nav-item relative w-full justify-center px-0"
              :class="{ 'admin-nav-item-active': activeGroupKey === 'plugins' }"
              :title="group.label"
              :aria-label="group.label"
              aria-haspopup="menu"
            >
              <component :is="group.icon" class="admin-nav-icon" aria-hidden="true" />
            </button>
          </n-dropdown>

          <div v-else>
            <button
              type="button"
              class="admin-group-btn"
              :class="{ 'admin-group-btn-active': activeGroupKey === 'plugins' && (!isExpanded('plugins') || activeMenuKey === 'plugins') }"
              :aria-expanded="isExpanded('plugins')"
              aria-controls="admin-nav-group-plugins"
              @click="toggleGroup('plugins')"
            >
              <component :is="group.icon" class="admin-nav-icon" aria-hidden="true" />
              <span class="flex-1 text-left truncate">{{ group.label }}</span>
              <IconChevronDown
                v-if="isExpanded('plugins')"
                class="w-3.5 h-3.5 shrink-0 text-ink-muted transition-transform"
                aria-hidden="true"
              />
              <IconChevronRight
                v-else
                class="w-3.5 h-3.5 shrink-0 text-ink-muted transition-transform"
                aria-hidden="true"
              />
            </button>

            <ul
              v-if="isExpanded('plugins') && group.direct"
              id="admin-nav-group-plugins"
              class="mt-0.5 ml-3.5 pl-2.5 border-l border-[var(--border)] space-y-0.5"
              role="list"
            >
              <li>
                <router-link
                  :to="group.direct.path"
                  class="admin-sub-item"
                  :class="{ 'admin-nav-item-active': activeMenuKey === group.direct.key }"
                  :aria-current="activeMenuKey === group.direct.key ? 'page' : undefined"
                  @click="emit('navigate')"
                >
                  <IconList class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
                  <span class="flex-1 truncate">插件列表</span>
                </router-link>
              </li>
              <li v-for="p in enabledPlugins" :key="p.id">
                <router-link
                  :to="{ name: 'admin-plugin-detail', params: { id: p.id } }"
                  class="admin-sub-item"
                  :class="{ 'admin-nav-item-active': activeMenuKey === pluginMenuKey(p.id) }"
                  :aria-current="activeMenuKey === pluginMenuKey(p.id) ? 'page' : undefined"
                  @click="emit('navigate')"
                >
                  <component :is="pluginIcon(p.id)" class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
                  <span class="flex-1 truncate">{{ p.name }}</span>
                </router-link>
              </li>
            </ul>
          </div>
        </template>
        <router-link
          v-else-if="group.direct"
          :to="group.direct.path"
          class="admin-nav-item"
          :class="{
            'admin-nav-item-active': activeSectionKey === group.direct.key,
            'justify-center px-0': railMode,
          }"
          :title="railMode ? group.label : undefined"
          :aria-label="railMode ? group.label : undefined"
          :aria-current="activeSectionKey === group.direct.key ? 'page' : undefined"
          @click="emit('navigate')"
        >
          <component :is="group.icon" class="admin-nav-icon" aria-hidden="true" />
          <span v-if="!railMode" class="truncate">{{ group.label }}</span>
        </router-link>

        <!-- Rail mode (64px): dropdown popover for 2nd-level children -->
        <n-dropdown
          v-else-if="railMode"
          :trigger="isDesktop ? 'hover' : 'click'"
          placement="right-start"
          :options="buildRailDropdownOptions(group)"
          :value="activeSectionKey"
          @select="onRailSelect"
        >
          <button
            type="button"
            class="admin-nav-item relative w-full justify-center px-0"
            :class="{ 'admin-nav-item-active': activeGroupKey === group.key }"
            :title="group.label"
            :aria-label="group.label"
            aria-haspopup="menu"
          >
            <component :is="group.icon" class="admin-nav-icon" aria-hidden="true" />
            <span
              v-if="groupMatchBadge(group) > 0"
              class="rail-badge-pill"
              :aria-label="groupMatchBadge(group) + ' 个待处理条目'"
            >
              {{ groupMatchBadge(group) > 99 ? '99+' : groupMatchBadge(group) }}
            </span>
            <span
              v-else-if="groupRunningBadge(group) > 0"
              class="rail-badge-dot animate-pulse"
              aria-hidden="true"
            ></span>
          </button>
        </n-dropdown>

        <!-- Expanded desktop / mobile drawer: collapsible 2-level group -->
        <div v-else>
          <button
            type="button"
            class="admin-group-btn"
            :class="{ 'admin-group-btn-active': activeGroupKey === group.key && !isExpanded(group.key) }"
            :aria-expanded="isExpanded(group.key)"
            :aria-controls="'admin-nav-group-' + group.key"
            @click="toggleGroup(group.key)"
          >
            <component :is="group.icon" class="admin-nav-icon" aria-hidden="true" />
            <span class="flex-1 text-left truncate">{{ group.label }}</span>
            <template v-if="!isExpanded(group.key)">
              <span
                v-if="groupMatchBadge(group) > 0"
                class="nav-badge-pill"
                :aria-label="groupMatchBadge(group) + ' 个待人工匹配条目'"
              >
                {{ groupMatchBadge(group) }}
              </span>
              <span
                v-if="groupRunningBadge(group) > 0"
                class="nav-badge-dot animate-pulse"
                aria-hidden="true"
              ></span>
            </template>
            <IconChevronDown
              v-if="isExpanded(group.key)"
              class="w-3.5 h-3.5 shrink-0 text-ink-muted transition-transform"
              aria-hidden="true"
            />
            <IconChevronRight
              v-else
              class="w-3.5 h-3.5 shrink-0 text-ink-muted transition-transform"
              aria-hidden="true"
            />
          </button>

          <ul
            v-if="isExpanded(group.key) && group.children"
            :id="'admin-nav-group-' + group.key"
            class="mt-0.5 ml-3.5 pl-2.5 border-l border-[var(--border)] space-y-0.5"
            role="list"
          >
            <li v-for="item in group.children" :key="item.key">
              <router-link
                :to="item.path"
                class="admin-sub-item"
                :class="{ 'admin-nav-item-active': activeSectionKey === item.key }"
                :aria-current="activeSectionKey === item.key ? 'page' : undefined"
                @click="emit('navigate')"
              >
                <component :is="item.icon" class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
                <span class="flex-1 truncate">{{ item.label }}</span>
                <span
                  v-if="item.badgeKey === 'matchQueue' && adminUi.matchQueueCount > 0"
                  class="nav-badge-pill"
                  :aria-label="adminUi.matchQueueCount + ' 个待人工匹配条目'"
                >
                  {{ adminUi.matchQueueCount }}
                </span>
                <span
                  v-if="item.badgeKey === 'runningTasks' && adminUi.runningTaskCount > 0"
                  class="nav-badge-dot animate-pulse"
                  aria-hidden="true"
                ></span>
              </router-link>
            </li>
          </ul>
        </div>
      </li>
    </ul>
  </div>
</template>

<script setup lang="ts">
import { computed, h, reactive, watch, type Component } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NDropdown, type DropdownOption } from 'naive-ui'
import { useMediaQuery } from '@vueuse/core'
import IconArrowLeft from '~icons/lucide/arrow-left'
import IconFileSearch from '~icons/lucide/file-search'
import IconList from '~icons/lucide/list'
import IconMessagesSquare from '~icons/lucide/messages-square'
import IconRoute from '~icons/lucide/route'
import IconPuzzle from '~icons/lucide/puzzle'
import IconChevronDown from '~icons/lucide/chevron-down'
import IconChevronRight from '~icons/lucide/chevron-right'
import {
  ADMIN_MENU_GROUPS,
  findAdminSection,
  type AdminGroupKey,
  type AdminMenuGroup,
} from './adminMenu'
import { useAdminUiStore } from '../../stores/adminUi'
import { useAdminPluginsStore } from '../../stores/adminPlugins'

defineProps<{
  railMode: boolean
}>()

const emit = defineEmits<{
  (e: 'navigate'): void
}>()

const route = useRoute()
const router = useRouter()
const adminUi = useAdminUiStore()
const adminPlugins = useAdminPluginsStore()
const isDesktop = useMediaQuery('(min-width: 1024px)')

const activeSectionKey = computed(() => findAdminSection(route.meta.adminSection).item.key)
const activeGroupKey = computed<AdminGroupKey>(() => findAdminSection(route.meta.adminSection).group.key)

const enabledPlugins = computed(() => adminPlugins.enabledPlugins)
const PLUGIN_KEY_PREFIX = 'plugin:'

function pluginMenuKey(id: string): string {
  return `${PLUGIN_KEY_PREFIX}${id}`
}

function pluginIcon(id: string): Component {
  switch (id) {
    case 'danmaku':
      return IconMessagesSquare
    case 'strm302':
      return IconRoute
    case 'mediainfo-keeper':
      return IconFileSearch
    default:
      return IconPuzzle
  }
}

// Highlight the active plugin's sub-item only while it is enabled; otherwise
// fall back to the fixed "插件列表" entry inside the same group.
const activeMenuKey = computed(() => {
  if (route.name === 'admin-plugin-detail') {
    const id = String(route.params.id || '')
    if (id && enabledPlugins.value.some((p) => p.id === id)) return pluginMenuKey(id)
  }
  return activeSectionKey.value
})

// Default: only the active group is expanded; users can freely open multiple groups
// and navigating to another group auto-expands the destination group.
const expandedGroups = reactive<Record<string, boolean>>({
  [activeGroupKey.value]: true,
})

watch(activeGroupKey, (groupKey) => {
  expandedGroups[groupKey] = true
})

// Switching directly between plugin detail routes (e.g. list -> detail or A -> B)
// does not change activeGroupKey, so expand the plugins group whenever a detail
// id becomes active (even if the user had collapsed the group).
const activePluginRouteId = computed(() =>
  route.name === 'admin-plugin-detail' ? String(route.params.id || '') : '',
)

watch(activePluginRouteId, (pluginId) => {
  if (pluginId) expandedGroups.plugins = true
})
function isExpanded(key: AdminGroupKey): boolean {
  return Boolean(expandedGroups[key])
}

function toggleGroup(key: AdminGroupKey) {
  expandedGroups[key] = !expandedGroups[key]
}

function groupMatchBadge(group: AdminMenuGroup): number {
  if (!group.children) return 0
  return group.children.some((c) => c.badgeKey === 'matchQueue') ? adminUi.matchQueueCount : 0
}

function groupRunningBadge(group: AdminMenuGroup): number {
  if (!group.children) return 0
  return group.children.some((c) => c.badgeKey === 'runningTasks') ? adminUi.runningTaskCount : 0
}

function buildRailDropdownOptions(group: AdminMenuGroup): DropdownOption[] {
  const children = group.children || []
  const items: DropdownOption[] = children.map((item) => {
    const badgeCount = adminUi.getBadgeCount(item.badgeKey)
    const suffix =
      item.badgeKey === 'matchQueue' && badgeCount > 0
        ? ` (${badgeCount})`
        : item.badgeKey === 'runningTasks' && badgeCount > 0
          ? ' · 运行中'
          : ''
    return {
      key: item.key,
      label: item.label + suffix,
      icon: () => h(item.icon, { class: 'w-4 h-4' }),
    }
  })
  return [
    {
      key: `header-${group.key}`,
      label: group.label,
      type: 'group',
      children: items,
    },
  ]
}

function buildPluginRailOptions(group: AdminMenuGroup): DropdownOption[] {
  const items: DropdownOption[] = [
    {
      key: 'plugins',
      label: '插件列表',
      icon: () => h(IconList, { class: 'w-4 h-4' }),
    },
  ]
  for (const p of enabledPlugins.value) {
    items.push({
      key: pluginMenuKey(p.id),
      label: p.name,
      icon: () => h(pluginIcon(p.id), { class: 'w-4 h-4' }),
    })
  }
  return [
    {
      key: `header-${group.key}`,
      label: group.label,
      type: 'group',
      children: items,
    },
  ]
}

function onRailSelect(key: string) {
  if (key.startsWith(PLUGIN_KEY_PREFIX)) {
    router.push({ name: 'admin-plugin-detail', params: { id: key.slice(PLUGIN_KEY_PREFIX.length) } })
  } else {
    const resolved = findAdminSection(key)
    router.push(resolved.item.path)
  }
  emit('navigate')
}
</script>

<style scoped>
.admin-back-link {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  padding: 0.45rem 0.625rem;
  border-radius: 0.5rem;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-secondary);
  background: var(--surface-sunken);
  border: 1px solid var(--border);
  transition: background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
  min-height: 36px;
}
.admin-back-link:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
  border-color: var(--border-strong);
}

.admin-nav-item,
.admin-group-btn {
  display: flex;
  align-items: center;
  gap: 0.625rem;
  width: 100%;
  padding: 0.475rem 0.625rem;
  border-radius: 0.5rem;
  font-size: 13px;
  font-weight: 500;
  color: var(--text-secondary);
  transition: background-color 0.15s ease, color 0.15s ease;
  min-height: 36px;
}
.admin-nav-item:hover,
.admin-group-btn:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}
.admin-group-btn-active {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}

.admin-sub-item {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  padding: 0.4rem 0.6rem;
  border-radius: 0.5rem;
  font-size: 12.5px;
  font-weight: 500;
  color: var(--text-secondary);
  transition: background-color 0.15s ease, color 0.15s ease;
  min-height: 33px;
}
.admin-sub-item:hover {
  background: var(--surface-hover);
  color: var(--text-primary);
}

.admin-nav-item-active {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}

.admin-nav-icon {
  width: 18px;
  height: 18px;
  flex-shrink: 0;
}

.nav-badge-pill {
  padding: 0.05rem 0.4rem;
  border-radius: 9999px;
  font-size: 10px;
  font-weight: 700;
  line-height: 1.3;
  background: var(--accent);
  color: var(--surface);
  flex-shrink: 0;
}

.nav-badge-dot {
  width: 7px;
  height: 7px;
  border-radius: 9999px;
  background: var(--accent);
  flex-shrink: 0;
}

.rail-badge-pill {
  position: absolute;
  top: 2px;
  right: 4px;
  padding: 0 4px;
  min-width: 15px;
  height: 15px;
  border-radius: 9999px;
  font-size: 9px;
  font-weight: 700;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--accent);
  color: var(--surface);
}

.rail-badge-dot {
  position: absolute;
  top: 6px;
  right: 9px;
  width: 7px;
  height: 7px;
  border-radius: 9999px;
  background: var(--accent);
}
</style>
