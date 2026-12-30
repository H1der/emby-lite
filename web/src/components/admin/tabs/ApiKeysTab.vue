<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">API Key 管理</h2>
        <p class="admin-section-desc">供外部脚本与第三方工具调用标准接口的 API Key 生命周期管理</p>
      </div>
    </div>
    <div class="flex flex-wrap gap-2 mb-3 max-w-xl">
      <n-input
        v-model:value="newKeyName"
        size="small"
        class="flex-1 min-w-[220px]"
        aria-label="新 API Key 备注名"
        placeholder="输入密钥备注名（如 MoviePilot）"
      />
      <n-button size="small" type="primary" @click="createKey">生成 Key</n-button>
    </div>
    <div
      v-if="createdPlainKey"
      class="mb-3 p-3 rounded-lg bg-[var(--accent-soft)] border border-[var(--border)] text-xs space-y-1"
    >
      <div class="text-[var(--text-primary)] font-semibold">新 API Key（仅展示一次，请立即复制保存）：</div>
      <div class="font-mono text-ink break-all">{{ createdPlainKey }}</div>
    </div>
    <div v-if="apiKeys.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无 API Key</div>
    <div v-else class="admin-list">
      <div
        v-for="k in apiKeys"
        :key="k.id"
        class="admin-row"
      >
        <div class="min-w-0 flex-1">
          <div class="text-xs font-semibold text-ink">{{ k.name }}</div>
          <div class="text-xs text-ink-muted">创建于 {{ formatTime(k.created_at) }}</div>
        </div>
        <n-button size="tiny" type="error" quaternary @click="deleteKey(k.id)">吊销</n-button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NInput, useMessage } from 'naive-ui'
import { apiFetch } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'

const message = useMessage()
const { confirmAction } = useConfirm()

const apiKeys = ref<any[]>([])
const newKeyName = ref('')
const createdPlainKey = ref('')

function formatTime(iso: string) {
  return iso ? new Date(iso).toLocaleString() : ''
}

async function load() {
  const k = await apiFetch('/api/admin/keys')
  apiKeys.value = k.items || []
}

async function createKey() {
  if (!newKeyName.value.trim()) return
  const res = await apiFetch('/api/admin/keys', {
    method: 'POST',
    body: JSON.stringify({ name: newKeyName.value.trim() }),
  })
  createdPlainKey.value = res.key
  newKeyName.value = ''
  message.success('API Key 已生成')
  await load()
}

async function deleteKey(id: string) {
  const ok = await confirmAction({
    title: '吊销 API Key',
    content: '吊销后使用该 Key 的客户端会立即失去访问权限，且无法恢复。',
    positiveText: '吊销',
  })
  if (!ok) return
  await apiFetch(`/api/admin/keys/${id}`, { method: 'DELETE' })
  message.success('API Key 已吊销')
  await load()
}

defineExpose({ load })
onMounted(load)
</script>
