<template>
  <div class="space-y-4 mx-auto w-full max-w-5xl">
    <div class="glass-panel rounded-xl p-4 sm:p-5 flex flex-wrap items-center justify-between gap-3">
      <div class="min-w-0">
        <h2 class="text-base font-semibold text-ink">插件管理</h2>
        <p class="text-xs text-ink-muted mt-0.5">
          统一管理内置插件的启用状态与配置入口。禁用插件后，其对应的播放联动与管理操作会被后端拦截。
        </p>
      </div>
      <n-button size="small" secondary :loading="loading" @click="load">刷新</n-button>
    </div>

    <div
      v-if="loadError"
      class="rounded-xl neu-inset px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
    >
      <span>{{ loadError }}</span>
      <n-button size="tiny" secondary @click="load">重试</n-button>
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
              :loading="!!toggling[p.id]"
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
import { onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NSpin, NSwitch, NTag, useMessage } from 'naive-ui'
import {
  clearStrm302Cache,
  getPlugins,
  setPluginEnabled,
  unwrapPluginToggle,
  type PluginInfo,
} from '../../../api/client'

const router = useRouter()
const message = useMessage()

const plugins = ref<PluginInfo[]>([])
const loading = ref(false)
const loadError = ref('')
const toggling = reactive<Record<string, boolean>>({})
const retryingCache = reactive<Record<string, boolean>>({})
const pendingCache = reactive<Record<string, string>>({})
let listSeq = 0
let mutationSeq = 0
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

async function load() {
  const seq = ++listSeq
  const mseq = mutationSeq
  loading.value = true
  loadError.value = ''
  try {
    const res = await getPlugins()
    if (seq !== listSeq || mseq !== mutationSeq) return
    const next = Array.isArray(res?.plugins) ? res.plugins : []
    plugins.value = next
    // Drop stale pending warnings for plugins no longer reporting a problem.
    for (const id of Object.keys(pendingCache)) {
      if (!next.some(p => p.id === id)) delete pendingCache[id]
    }
  } catch (e: any) {
    if (seq !== listSeq || mseq !== mutationSeq) return
    loadError.value = e?.message || '加载插件列表失败'
    message.error(loadError.value)
  } finally {
    if (seq === listSeq) loading.value = false
  }
}

function currentPlugin(id: string): PluginInfo | undefined {
  return plugins.value.find(p => p.id === id)
}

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
  if (toggling[id] || retryingCache[id]) return
  toggling[id] = true
  mutationSeq += 1
  let needResync = false
  try {
    const res = await setPluginEnabled(id, nextEnabled)
    const { plugin: updated, warning, cache_invalidation_pending } = unwrapPluginToggle(res)
    const target = currentPlugin(id)
    if (!target) return
    if (updated) Object.assign(target, updated)
    else target.enabled = nextEnabled
    applyPendingWarning(id, target.name, warning, cache_invalidation_pending)
    if (!warning && !cache_invalidation_pending) {
      message.success(nextEnabled ? `已启用 ${target.name}` : `已禁用 ${target.name}`)
    }
  } catch (e: any) {
    message.error(e?.message || '切换插件状态失败')
    needResync = true
  } finally {
    toggling[id] = false
    mutationSeq += 1
  }
  if (needResync) {
    await load()
  }
}

async function retryCache(plugin: PluginInfo) {
  const id = plugin.id
  if (retryingCache[id] || toggling[id]) return
  retryingCache[id] = true
  mutationSeq += 1
  try {
    await clearStrm302Cache()
    delete pendingCache[id]
    message.success('缓存清理已重试完成')
  } catch (e: any) {
    message.error(e?.message || '重试清理缓存失败')
  } finally {
    retryingCache[id] = false
    mutationSeq += 1
  }
}


function openDetail(id: string) {
  router.push({ name: 'admin-plugin-detail', params: { id } })
}

defineExpose({ load })
onMounted(load)
</script>
