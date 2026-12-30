<template>
  <section class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">受控白名单深度删除策略 (DeepDelete)</h2>
        <p class="admin-section-desc">默认关闭；开启后仅允许删除媒体库根目录与额外白名单内的媒体文件、伴生文件与空父目录</p>
      </div>
      <div class="admin-section-actions">
        <n-button size="tiny" type="primary" :loading="ddSaving" :disabled="!loaded || !!loadError" @click="saveDeepDeleteCfg">保存安全策略</n-button>
      </div>
    </div>
    <div v-if="masterEnabled === false" class="mb-3 admin-well px-3 py-2 text-xs text-ink-muted">
      插件当前处于禁用状态：深度删除运行态已停用，安全策略仍可编辑并保存。
    </div>
    <div v-if="loadError" class="mb-3 admin-well px-3 py-2 text-xs text-error flex items-center justify-between gap-3">
      <span>加载失败：{{ loadError }}</span>
      <n-button size="tiny" secondary @click="load">重试</n-button>
    </div>
    <div
      :inert="!loaded || !!loadError"
      :class="(!loaded || !!loadError) ? 'opacity-60 pointer-events-none select-none' : ''"
      class="space-y-3"
    >
      <div class="admin-row">
        <div class="min-w-0 flex-1">
          <div class="text-sm font-semibold text-ink">允许管理员执行深度物理删除 (DeepDelete)</div>
          <div class="text-xs text-ink-muted">
            默认关闭。开启后仅允许删除位于「媒体库根目录 ∪ 下方额外白名单」内的媒体文件、伴生文件与空父目录，严格禁止符号链接越界与根目录删除。
          </div>
        </div>
        <n-switch v-model:value="ddCfg.enable_deep_delete" class="shrink-0" aria-label="允许管理员执行深度物理删除" />
      </div>
      <div class="space-y-1.5 pt-1 border-t border-[var(--border)]">
        <div class="flex items-center justify-between">
          <span class="text-xs font-medium text-ink-secondary">额外允许删除的白名单目录</span>
          <n-button size="tiny" dashed @click="pickerOpen = true">+ 添加目录</n-button>
        </div>
        <div v-if="ddCfg.deep_delete_allowed_paths.length === 0" class="text-xs text-ink-muted">
          未添加额外白名单（默认仅覆盖各媒体库配置的物理根目录）
        </div>
        <div
          v-for="(p, idx) in ddCfg.deep_delete_allowed_paths"
          :key="p"
          class="admin-row text-xs font-mono"
        >
          <span class="min-w-0 flex-1 truncate">{{ p }}</span>
          <n-button size="tiny" type="error" quaternary class="shrink-0" @click="ddCfg.deep_delete_allowed_paths.splice(idx, 1)">
            移除
          </n-button>
        </div>
      </div>
    </div>

    <DirectoryPicker
      v-model:show="pickerOpen"
      title="选择允许深度删除的白名单目录"
      :selected-paths="ddCfg.deep_delete_allowed_paths"
      @select="onPickerSelect"
    />
  </section>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { NButton, NSwitch, useMessage } from 'naive-ui'
import { getEnhanceConfig, patchEnhanceConfig } from '../../../api/client'
import DirectoryPicker from '../../DirectoryPicker.vue'

withDefaults(defineProps<{ embedded?: boolean; masterEnabled?: boolean }>(), {
  embedded: false,
  masterEnabled: true,
})
const message = useMessage()
const pickerOpen = ref(false)
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const ddSaving = ref(false)
const dirty = ref(false)
let responseSeq = 0
let applying = false
let editVersion = 0
const ddCfg = reactive({
  enable_deep_delete: false,
  deep_delete_allowed_paths: [] as string[],
})

watch(
  ddCfg,
  () => {
    if (!applying) {
      editVersion += 1
      dirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)

function applyDeepDelete(src: any) {
  applying = true
  try {
    if (src && Object.prototype.hasOwnProperty.call(src, 'enable_deep_delete')) {
      ddCfg.enable_deep_delete = Boolean(src.enable_deep_delete)
    }
    if (src && Object.prototype.hasOwnProperty.call(src, 'deep_delete_allowed_paths')) {
      ddCfg.deep_delete_allowed_paths = Array.isArray(src.deep_delete_allowed_paths)
        ? [...src.deep_delete_allowed_paths]
        : []
    }
  } finally {
    applying = false
  }
}

function onPickerSelect(path: string) {
  if (path && !ddCfg.deep_delete_allowed_paths.includes(path)) {
    ddCfg.deep_delete_allowed_paths.push(path)
  }
  pickerOpen.value = false
}

async function load() {
  if (dirty.value) return
  const seq = ++responseSeq
  const versionAtStart = editVersion
  loading.value = true
  loaded.value = false
  loadError.value = ''
  try {
    const enh = await getEnhanceConfig()
    if (seq !== responseSeq) return
    if (!dirty.value && editVersion === versionAtStart) {
      applyDeepDelete(enh)
      dirty.value = false
    }
    loaded.value = true
  } catch (e: any) {
    if (seq !== responseSeq) return
    loadError.value = e?.message || '加载深度删除配置失败'
    loaded.value = false
    message.error(loadError.value)
  } finally {
    if (seq === responseSeq) loading.value = false
  }
}

async function saveDeepDeleteCfg() {
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  ddSaving.value = true
  const versionAtSave = editVersion
  try {
    const saved = await patchEnhanceConfig({
      enable_deep_delete: ddCfg.enable_deep_delete,
      deep_delete_allowed_paths: [...ddCfg.deep_delete_allowed_paths],
    })
    responseSeq += 1
    loading.value = false
    if (editVersion === versionAtSave) {
      applyDeepDelete(saved)
      dirty.value = false
    }
    loaded.value = true
    loadError.value = ''
    message.success('深度删除安全策略已保存')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    ddSaving.value = false
  }
}

defineExpose({ load })
</script>
