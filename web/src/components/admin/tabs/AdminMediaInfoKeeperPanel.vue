<template>
  <div :class="embedded ? 'space-y-5 mx-auto w-full max-w-5xl' : 'space-y-5 mx-auto w-full max-w-5xl'">
    <div
      v-if="masterEnabled === false"
      class="rounded-xl neu-inset px-4 py-3 text-xs text-ink-muted leading-relaxed"
    >
      MediaInfoKeeper 插件当前处于禁用状态：配置仍可查看和保存，但运行态增强与动作任务已停用；启用上方「启用插件」开关后立即恢复。
    </div>

    <n-tabs v-model:value="activeTab" type="line">
      <n-tab-pane name="mediainfo" tab="媒体信息" display-directive="show:lazy">
        <AdminMediaInfoCard ref="mediaInfoRef" :plugin-enabled="masterEnabled" />
      </n-tab-pane>
      <n-tab-pane name="intro-detect" tab="片头片尾自动检测" display-directive="show:lazy">
        <AdminIntroAutoDetectCard ref="introAutoRef" :master-enabled="masterEnabled" />
      </n-tab-pane>
      <n-tab-pane name="metadata" tab="元数据增强" display-directive="show:lazy">
        <AdminMetadataEnhanceCard ref="metadataRef" :master-enabled="masterEnabled" />
      </n-tab-pane>
      <n-tab-pane name="enhance" tab="显示与体验增强" display-directive="show:lazy">
        <div class="space-y-5">
          <DisplayEnhanceTab ref="displayRef" embedded :master-enabled="masterEnabled" />
          <AdminMaintenanceCard ref="maintenanceRef" :master-enabled="masterEnabled" />
          <AdminLoggingConfigCard ref="loggingRef" :master-enabled="masterEnabled" />
        </div>
      </n-tab-pane>
      <n-tab-pane name="deep-delete" tab="深度删除" display-directive="show:lazy">
        <AdminDeepDeleteCard ref="deepDeleteRef" embedded :master-enabled="masterEnabled" />
      </n-tab-pane>
    </n-tabs>
  </div>
</template>

<script setup lang="ts">
import { nextTick, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NTabPane, NTabs } from 'naive-ui'
import AdminMediaInfoCard from './AdminMediaInfoCard.vue'
import AdminIntroAutoDetectCard from './AdminIntroAutoDetectCard.vue'
import AdminMetadataEnhanceCard from './AdminMetadataEnhanceCard.vue'
import AdminMaintenanceCard from './AdminMaintenanceCard.vue'
import AdminLoggingConfigCard from './AdminLoggingConfigCard.vue'
import AdminDeepDeleteCard from './AdminDeepDeleteCard.vue'
import DisplayEnhanceTab from './DisplayEnhanceTab.vue'

withDefaults(defineProps<{ embedded?: boolean; masterEnabled?: boolean }>(), {
  embedded: false,
  masterEnabled: true,
})

const TAB_NAMES = ['mediainfo', 'intro-detect', 'metadata', 'enhance', 'deep-delete'] as const
type TabName = (typeof TAB_NAMES)[number]

const route = useRoute()
const router = useRouter()

function normalizeTab(raw: unknown): TabName | null {
  const val = Array.isArray(raw) ? raw[0] : raw
  return typeof val === 'string' && (TAB_NAMES as readonly string[]).includes(val) ? (val as TabName) : null
}

const activeTab = ref<TabName>(normalizeTab(route.query.tab) ?? 'mediainfo')

const mediaInfoRef = ref<InstanceType<typeof AdminMediaInfoCard> | null>(null)
const introAutoRef = ref<InstanceType<typeof AdminIntroAutoDetectCard> | null>(null)
const metadataRef = ref<InstanceType<typeof AdminMetadataEnhanceCard> | null>(null)
const displayRef = ref<InstanceType<typeof DisplayEnhanceTab> | null>(null)
const maintenanceRef = ref<InstanceType<typeof AdminMaintenanceCard> | null>(null)
const loggingRef = ref<InstanceType<typeof AdminLoggingConfigCard> | null>(null)
const deepDeleteRef = ref<InstanceType<typeof AdminDeepDeleteCard> | null>(null)

async function loadActiveTab(tab: TabName = activeTab.value) {
  if (tab === 'mediainfo') {
    await mediaInfoRef.value?.load?.()
  } else if (tab === 'intro-detect') {
    await introAutoRef.value?.load?.()
  } else if (tab === 'metadata') {
    await metadataRef.value?.load?.()
  } else if (tab === 'enhance') {
    await Promise.all([
      displayRef.value?.load?.(),
      maintenanceRef.value?.load?.(),
      loggingRef.value?.load?.(),
    ])
  } else if (tab === 'deep-delete') {
    await deepDeleteRef.value?.load?.()
  }
}

function syncTabQuery(tab: TabName) {
  if (normalizeTab(route.query.tab) === tab) return
  void router.replace({ query: { ...route.query, tab } }).catch(() => {})
}

watch(
  () => route.query.tab,
  (raw) => {
    const next = normalizeTab(raw)
    if (next && next !== activeTab.value) activeTab.value = next
  },
)

watch(activeTab, async (tab) => {
  syncTabQuery(tab)
  await nextTick()
  await loadActiveTab(tab)
})

onMounted(() => {
  syncTabQuery(activeTab.value)
})

async function load() {
  await nextTick()
  await loadActiveTab()
}

defineExpose({ load })
</script>
