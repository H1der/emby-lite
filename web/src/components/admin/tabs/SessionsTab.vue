<template>
  <div class="grid grid-cols-1 lg:grid-cols-2 lg:divide-x lg:divide-[var(--border)]">
    <section class="pb-6 border-b border-[var(--border)] lg:border-b-0 lg:pb-0 lg:pr-8">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">历史登录设备</h2>
          <p class="admin-section-desc">按用户与设备记录登录历史，可封禁设备或踢下线</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" secondary @click="load">刷新</n-button>
        </div>
      </div>
      <div v-if="devices.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无设备记录</div>
      <div v-else class="admin-list max-h-[480px] overflow-y-auto overflow-x-hidden">
        <div
          v-for="d in devices"
          :key="d.user_id + ':' + d.device_id"
          class="admin-row"
        >
          <div class="min-w-0 flex-1">
            <div class="text-xs font-semibold text-ink truncate">
              {{ d.username || d.user_id }} · {{ d.client }} ({{ d.device_name }})
              <n-tag v-if="d.blocked" size="tiny" type="error" class="ml-1">已封禁</n-tag>
            </div>
            <div class="text-xs text-ink-muted">
              IP: {{ d.ip }} · 最近活跃：{{ formatTime(d.last_seen_at) }}
            </div>
          </div>
          <div class="flex items-center gap-1 shrink-0">
            <n-button size="tiny" secondary @click="toggleBlock(d)">
              {{ d.blocked ? '解封' : '封禁' }}
            </n-button>
            <n-button size="tiny" type="error" quaternary @click="removeDevice(d)">踢下线</n-button>
          </div>
        </div>
      </div>
    </section>

    <section class="pt-6 lg:pt-0 lg:pl-8">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">活跃播放会话</h2>
          <p class="admin-section-desc">实时播放中的客户端与终止操作</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" secondary @click="load">刷新</n-button>
        </div>
      </div>
      <div v-if="sessions.length === 0" class="py-6 text-center text-xs text-ink-muted">当前无活跃播放</div>
      <div v-else class="admin-list max-h-[480px] overflow-y-auto overflow-x-hidden">
        <div
          v-for="s in sessions"
          :key="s.play_session_id"
          class="admin-row"
        >
          <div class="min-w-0 flex-1">
            <div class="text-xs font-semibold text-ink truncate">
              {{ s.username }} 正在观看：{{ s.item_name || s.item_id }}
            </div>
            <div class="text-xs text-ink-muted">
              {{ s.client }} ({{ s.device_name }}) · {{ s.is_paused ? '已暂停' : '播放中' }}
            </div>
          </div>
          <n-button size="tiny" type="error" secondary @click="killSession(s.play_session_id)">终止</n-button>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NTag, useMessage } from 'naive-ui'
import { apiFetch } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'

const message = useMessage()
const { confirmAction } = useConfirm()

const devices = ref<any[]>([])
const sessions = ref<any[]>([])

function formatTime(iso: string) {
  return iso ? new Date(iso).toLocaleString() : ''
}

async function load() {
  const [d, s] = await Promise.all([
    apiFetch('/api/admin/devices'),
    apiFetch('/api/admin/sessions'),
  ])
  devices.value = d.items || []
  sessions.value = s.items || []
}

async function toggleBlock(d: any) {
  await apiFetch(`/api/admin/devices/${d.user_id}/${encodeURIComponent(d.device_id)}/block`, {
    method: 'POST',
    body: JSON.stringify({ blocked: !d.blocked }),
  })
  message.success(d.blocked ? '设备已解封' : '设备已封禁并注销登录')
  await load()
}

async function removeDevice(d: any) {
  const ok = await confirmAction({
    title: '移除设备',
    content: `将把设备「${d.device_name || d.device_id}」踢下线并删除其记录，该设备需要重新登录。`,
    positiveText: '踢下线',
  })
  if (!ok) return
  await apiFetch(`/api/admin/devices/${d.user_id}/${encodeURIComponent(d.device_id)}`, { method: 'DELETE' })
  message.success('已踢下线并移除设备记录')
  await load()
}

async function killSession(sid: string) {
  const ok = await confirmAction({
    title: '终止播放会话',
    content: '正在播放的客户端会被立即中断。',
    positiveText: '终止',
  })
  if (!ok) return
  await apiFetch(`/api/admin/sessions/${encodeURIComponent(sid)}`, { method: 'DELETE' })
  message.success('播放会话已终止')
  await load()
}

defineExpose({ load })
onMounted(load)
</script>
