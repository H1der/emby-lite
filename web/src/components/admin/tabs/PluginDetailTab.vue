<template>
  <div class="space-y-4 mx-auto w-full max-w-5xl">
    <div class="glass-panel rounded-xl p-4 sm:p-5 space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex items-center gap-3 min-w-0">
          <n-button size="small" secondary @click="goBack">
            <template #icon><IconArrowLeft class="w-4 h-4" aria-hidden="true" /></template>
            插件管理
          </n-button>
          <div class="min-w-0">
            <div class="flex items-center flex-wrap gap-1.5">
              <h2 class="text-base font-semibold text-ink truncate">
                {{ plugin?.name || pluginId || '插件配置' }}
              </h2>
              <n-tag v-if="plugin" size="tiny" :bordered="false">v{{ plugin.version || '1.0.0' }}</n-tag>
              <n-tag v-if="plugin?.built_in" size="tiny" type="info" :bordered="false">内置</n-tag>
              <n-tag v-if="plugin" size="tiny" :type="categoryTagType(plugin.category)" :bordered="false">
                {{ categoryLabel(plugin.category) }}
              </n-tag>
            </div>
            <p v-if="plugin" class="text-xs text-ink-muted mt-0.5">{{ plugin.description || '暂无描述' }}</p>
          </div>
        </div>

        <div v-if="plugin" class="flex items-center gap-2 shrink-0">
          <span class="text-xs text-ink-secondary">启用插件</span>
          <n-switch
            :value="plugin.enabled"
            :loading="switching"
            :aria-label="`启用或禁用 ${plugin.name}`"
            @update:value="toggleEnabled"
          />
        </div>
      </div>

      <div
        v-if="loadError"
        class="rounded-xl neu-inset px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
      >
        <span>{{ loadError }}</span>
        <n-button size="tiny" secondary @click="load">重试</n-button>
      </div>
      <div
        v-if="pendingWarning"
        class="rounded-xl neu-inset px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
      >
        <span>{{ pendingWarning }}</span>
        <n-button size="tiny" secondary :loading="retryingCache" @click="retryPendingCache">
          重试清理缓存
        </n-button>
      </div>
    </div>

    <n-spin :show="loading && !plugin">
      <!-- Unknown plugin id: friendly explanation + way back -->
      <div
        v-if="!loading && notFound"
        class="glass-panel rounded-xl p-6 flex flex-col items-center text-center gap-3"
      >
        <div class="text-sm font-semibold text-ink">未找到插件「{{ pluginId }}」</div>
        <p class="text-xs text-ink-muted max-w-md">
          该插件可能尚未注册或已被移除。请返回插件管理列表查看当前可用的内置插件。
        </p>
        <n-button size="small" type="primary" secondary @click="goBack">返回插件管理</n-button>
      </div>

      <template v-else-if="plugin">
        <!-- Known built-in plugin config panels -->
        <DanmakuTab
          v-if="pluginId === 'danmaku'"
          ref="danmakuRef"
          embedded
          :master-enabled="plugin.enabled"
        />
        <AdminStrm302Panel
          v-else-if="pluginId === 'strm302'"
          ref="strm302Ref"
          embedded
          :master-enabled="plugin.enabled"
        />
        <AdminMetaTubePanel
          v-else-if="pluginId === 'metatube'"
          ref="metatubeRef"
          embedded
          :master-enabled="plugin.enabled"
        />
        <AdminMediaInfoKeeperPanel
          v-else-if="pluginId === 'mediainfo-keeper'"
          ref="mediainfoRef"
          embedded
          :master-enabled="plugin.enabled"
        />
        <div v-else class="glass-panel rounded-xl p-6 text-center text-xs text-ink-muted">
          该插件暂无可视化配置面板，可通过上方总开关启用或禁用它。
        </div>
      </template>
    </n-spin>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, NSpin, NSwitch, NTag, useMessage } from 'naive-ui'
import IconArrowLeft from '~icons/lucide/arrow-left'
import { clearStrm302Cache, type PluginInfo } from '../../../api/client'
import { useAdminPluginsStore } from '../../../stores/adminPlugins'
import DanmakuTab from './DanmakuTab.vue'
import AdminStrm302Panel from '../../AdminStrm302Panel.vue'
import AdminMediaInfoKeeperPanel from './AdminMediaInfoKeeperPanel.vue'
import AdminMetaTubePanel from './AdminMetaTubePanel.vue'

const route = useRoute()
const router = useRouter()
const message = useMessage()

const pluginId = computed(() => String(route.params.id || ''))
const adminPlugins = useAdminPluginsStore()
// Store is the single source of truth for plugin state, so a toggle committed
// elsewhere (e.g. on the plugin list) reflects here live. Local fallback only
// bridges the brief window before the store hydrated for this id.
const fallbackPlugin = ref<PluginInfo | null>(null)
const storePlugin = computed(() => adminPlugins.findPlugin(pluginId.value))
const plugin = computed<PluginInfo | null>(() => storePlugin.value ?? fallbackPlugin.value)
const loading = ref(false)
const loadError = ref('')
const notFound = ref(false)
const switching = computed(() => adminPlugins.isToggling(pluginId.value))

const pendingWarning = ref('')
const retryingCache = ref(false)
let requestSeq = 0
let toggleToken = 0
let retryToken = 0
let active = true
const danmakuRef = ref<InstanceType<typeof DanmakuTab> | null>(null)
const strm302Ref = ref<InstanceType<typeof AdminStrm302Panel> | null>(null)
const mediainfoRef = ref<InstanceType<typeof AdminMediaInfoKeeperPanel> | null>(null)
const metatubeRef = ref<InstanceType<typeof AdminMetaTubePanel> | null>(null)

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

function goBack() {
  router.push({ name: 'admin-plugins' })
}

async function load() {
  const id = pluginId.value
  const seq = ++requestSeq
  pendingWarning.value = ''
  if (!id) {
    notFound.value = true
    fallbackPlugin.value = null
    loading.value = false
    return
  }
  loading.value = true
  loadError.value = ''
  notFound.value = false
  try {
    const result = await adminPlugins.fetchPluginDetail(id)
    if (!active || seq !== requestSeq || pluginId.value !== id) return
    if (result.stale) {
      // A newer write (toggle/upsert) landed while this GET was in flight.
      // Never overwrite it; just derive what we can from the store.
      if (result.plugin) fallbackPlugin.value = result.plugin
    } else if (result.plugin) {
      fallbackPlugin.value = result.plugin
    } else {
      notFound.value = true
      fallbackPlugin.value = null
    }
  } catch (e: any) {
    if (!active || seq !== requestSeq || pluginId.value !== id) return
    if (e?.status === 404) {
      notFound.value = true
      fallbackPlugin.value = null
    } else {
      loadError.value = e?.message || '加载插件信息失败'
      message.error(loadError.value)
    }
  } finally {
    if (seq === requestSeq && pluginId.value === id) loading.value = false
  }
  if (!active || seq !== requestSeq || pluginId.value !== id) return
  await reloadChild(seq, id)
}

async function reloadChild(seq = requestSeq, id = pluginId.value) {
  if (!plugin.value || seq !== requestSeq || pluginId.value !== id) return
  try {
    if (id === 'danmaku') await danmakuRef.value?.load?.()
    else if (id === 'strm302') await strm302Ref.value?.loadConfig?.()
    else if (id === 'mediainfo-keeper') await mediainfoRef.value?.load?.()
    else if (id === 'metatube') await metatubeRef.value?.load?.()
  } catch {
    // Child panels surface their own load errors.
  }
}

async function toggleEnabled(next: boolean) {
  const current = plugin.value
  if (!current || adminPlugins.isToggling(current.id) || retryingCache.value) return
  const id = current.id
  const token = ++toggleToken
  let needResync = false
  try {
    // The store executes the PUT and writes shared state even if the user
    // navigates away mid-flight; local token only gates this page's feedback.
    const outcome = await adminPlugins.togglePlugin(id, next)
    if (!active || token !== toggleToken || pluginId.value !== id || outcome.stale) return
    const name = outcome.plugin?.name || plugin.value?.name || id
    if (outcome.warning || outcome.cache_invalidation_pending) {
      pendingWarning.value = outcome.warning
        ? `状态已切换，但存在待重试清理：${outcome.warning}`
        : '状态已切换，但缓存清理待重试，可点击重试清理缓存'
      message.warning(pendingWarning.value)
    } else {
      pendingWarning.value = ''
      message.success(next ? `已启用 ${name}` : `已禁用 ${name}`)
    }
  } catch (e: any) {
    if (!active || token !== toggleToken || pluginId.value !== id) return
    message.error(e?.message || '切换插件状态失败')
    needResync = true
  }
  if (needResync && active && token === toggleToken && pluginId.value === id) {
    // Resync with the persisted state so the master switch never lies.
    await load()
  }
}

async function retryPendingCache() {
  const current = plugin.value
  if (!current || retryingCache.value || adminPlugins.isToggling(current.id)) return
  const id = current.id
  const token = ++retryToken
  retryingCache.value = true
  try {
    await clearStrm302Cache()
    if (!active || token !== retryToken || pluginId.value !== id) return
    pendingWarning.value = ''
    message.success('缓存清理已重试完成')
  } catch (e: any) {
    if (active && token === retryToken && pluginId.value === id) {
      message.error(e?.message || '重试清理缓存失败')
    }
  } finally {
    if (token === retryToken) retryingCache.value = false
  }
}

watch(pluginId, () => {
  requestSeq += 1
  toggleToken += 1
  retryToken += 1
  fallbackPlugin.value = null
  loadError.value = ''
  pendingWarning.value = ''
  notFound.value = false
  retryingCache.value = false
  void load()
})

defineExpose({ load })
onMounted(() => {
  void load()
})
onBeforeUnmount(() => {
  active = false
})
</script>
