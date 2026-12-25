<template>
  <div class="space-y-4 mx-auto w-full max-w-5xl">
    <div class="glass-panel rounded-xl p-4 sm:p-5 flex flex-wrap items-center justify-between gap-3">
      <div class="min-w-0">
        <h2 class="text-base font-semibold text-ink">插件管理</h2>
        <p class="text-xs text-ink-muted mt-0.5">
          统一管理内置插件的启用状态与配置入口。禁用插件后，其对应的播放联动与管理操作会被后端拦截。
        </p>
      </div>
      <n-button size="small" secondary :loading="loading" @click="refreshFromButton">刷新</n-button>
    </div>

    <div
      v-if="loadError"
      class="rounded-xl neu-inset px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
    >
      <span>{{ loadError }}</span>
      <n-button size="tiny" secondary @click="refreshFromButton">重试</n-button>
    </div>

    <n-spin :show="loading && plugins.length === 0">
      <div v-if="plugins.length > 0" class="grid grid-cols-1 gap-3">
        <div
          v-for="p in plugins"
          :key="p.id"
          class="glass-panel rounded-xl p-4 flex flex-col sm:flex-row sm:items-center gap-4"
        >
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex items-center flex-wrap gap-1.5">
              <span class="text-sm font-semibold text-ink">{{ p.name }}</span>
              <n-tag size="tiny" :bordered="false">v{{ p.version || '1.0.0' }}</n-tag>
              <n-tag v-if="p.built_in" size="tiny" type="info" :bordered="false">内置</n-tag>
              <n-tag size="tiny" :type="categoryTagType(p.category)" :bordered="false">
                {{ categoryLabel(p.category) }}
              </n-tag>
              <n-tag size="tiny" :type="p.enabled ? 'success' : 'default'" :bordered="false">
                {{ p.enabled ? '已启用' : '已禁用' }}
              </n-tag>
            </div>
            <p class="text-xs text-ink-muted leading-relaxed">{{ p.description || '暂无描述' }}</p>
            <p class="text-[11px] text-ink-muted/80 font-mono">{{ p.id }}</p>
          </div>
            <div
              v-if="pendingCache[p.id]"
              class="mt-1.5 rounded-lg neu-inset px-3 py-2 text-[11px] text-ink-muted flex flex-wrap items-center justify-between gap-2"
            >
              <span>{{ pendingCache[p.id] }}</span>
              <n-button
                size="tiny"
                secondary
                :loading="!!retryingCache[p.id]"
                @click="retryCache(p)"
              >
                重试清理缓存
              </n-button>
            </div>
          <div class="flex items-center gap-2 shrink-0">
            <n-switch
              :value="p.enabled"
              :loading="isToggling(p.id)"
              :aria-label="`启用或禁用 ${p.name}`"
              @update:value="(val: boolean) => togglePlugin(p, val)"
            />
            <n-button size="small" type="primary" secondary @click="openDetail(p.id)">配置</n-button>
          </div>
        </div>
      </div>
      <div v-else-if="!loading && !loadError" class="rounded-xl neu-inset px-4 py-8 text-center text-xs text-ink-muted">
        暂无已注册的插件
      </div>
    </n-spin>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NSpin, NSwitch, NTag, useMessage } from 'naive-ui'
import { clearStrm302Cache, type PluginInfo } from '../../../api/client'
import { useAdminPluginsStore } from '../../../stores/adminPlugins'

const router = useRouter()
const message = useMessage()

const adminPlugins = useAdminPluginsStore()
const plugins = computed(() => adminPlugins.plugins)
const loading = computed(() => adminPlugins.loading)
const loadError = ref('')
const retryingCache = reactive<Record<string, boolean>>({})
const pendingCache = reactive<Record<string, string>>({})
let active = true

function categoryLabel(category: string) {
  switch (category) {
    case 'playback':
      return '播放体验'
    case 'metadata':
      return '元数据'
    case 'other':
      return '其他'
    default:
      return category || '其他'
  }
}

function categoryTagType(category: string): 'info' | 'success' | 'default' | 'warning' {
  switch (category) {
    case 'playback':
      return 'info'
    case 'metadata':
      return 'success'
    default:
      return 'default'
  }
}

function isToggling(id: string) {
  return adminPlugins.isToggling(id)
}

function currentPlugin(id: string): PluginInfo | undefined {
  return adminPlugins.findPlugin(id)
}

function prunePendingCache() {
  for (const id of Object.keys(pendingCache)) {
    if (!currentPlugin(id)) delete pendingCache[id]
  }
}

async function load(force = false) {
  if (!force && adminPlugins.loaded) {
    loadError.value = ''
    prunePendingCache()
    return
  }
  const seq = ++listReqSeq
  loadError.value = ''
  try {
    await adminPlugins.refresh({ force })
    if (!active || seq !== listReqSeq) return
    prunePendingCache()
  } catch (e: any) {
    if (!active || seq !== listReqSeq) return
    loadError.value = e?.message || '加载插件列表失败'
    throw e
  }
}

async function refreshFromButton() {
  try {
    await load(true)
  } catch (e: any) {
    message.error(e?.message || '加载插件列表失败')
  }
}
let listReqSeq = 0

function applyPendingWarning(id: string, name: string, warning?: string, pending?: boolean) {
  if (warning || pending) {
    const text = warning
      ? `状态已切换，但存在待重试清理：${warning}`
      : '状态已切换，但缓存清理待重试'
    pendingCache[id] = text
    message.warning(`${name}：${text}`)
    return
  }
  delete pendingCache[id]
}

async function togglePlugin(plugin: PluginInfo, nextEnabled: boolean) {
  const id = plugin.id
  if (adminPlugins.isToggling(id) || retryingCache[id]) return
  let needResync = false
  try {
    // The store performs the PUT and updates shared state regardless of which
    // route initiated the toggle; local flags only gate this page's UI feedback.
    const outcome = await adminPlugins.togglePlugin(id, nextEnabled)
    if (outcome.stale || !active) return
    const name = outcome.plugin?.name || currentPlugin(id)?.name || plugin.name || id
    applyPendingWarning(id, name, outcome.warning, outcome.cache_invalidation_pending)
    if (!outcome.warning && !outcome.cache_invalidation_pending) {
      message.success(nextEnabled ? `已启用 ${name}` : `已禁用 ${name}`)
    }
  } catch (e: any) {
    if (!active) return
    message.error(e?.message || '切换插件状态失败')
    needResync = true
  }
  if (needResync && active) {
    try {
      await load(true)
    } catch (e: any) {
      if (active) message.error(e?.message || '加载插件列表失败')
    }
  }
}

async function retryCache(plugin: PluginInfo) {
  const id = plugin.id
  if (retryingCache[id] || adminPlugins.isToggling(id)) return
  retryingCache[id] = true
  try {
    await clearStrm302Cache()
    delete pendingCache[id]
    if (active) message.success('缓存清理已重试完成')
  } catch (e: any) {
    if (active) message.error(e?.message || '重试清理缓存失败')
  } finally {
    retryingCache[id] = false
  }
}

function openDetail(id: string) {
  router.push({ name: 'admin-plugin-detail', params: { id } })
}

defineExpose({ load })
onMounted(() => {
  load().catch((e: any) => {
    if (active) message.error(e?.message || '加载插件列表失败')
  })
})
onBeforeUnmount(() => {
  active = false
})
</script>
