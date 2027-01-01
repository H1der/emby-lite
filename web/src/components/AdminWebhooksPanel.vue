<template>
  <div>
    <!-- Notification Enhancement Policy -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">通知增强策略</h2>
          <p class="admin-section-desc">收藏剧集更新通知与接管系统新媒体通知 (library.new)</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="small" type="primary" :loading="savingNotifPolicy" @click="saveNotifPolicy">保存策略</n-button>
        </div>
      </div>
      <div class="admin-list">
        <div class="admin-row">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-semibold text-ink">启用收藏剧集更新通知</div>
            <div class="text-xs text-ink-muted">当用户收藏的剧集有新集入库时推送 <code>favorites.update</code> 事件</div>
          </div>
          <n-switch v-model:value="notifPolicy.enable_notification_enhance" aria-label="启用收藏剧集更新通知" />
        </div>
        <div class="admin-row">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-semibold text-ink">接管系统新媒体通知 (library.new)</div>
            <div class="text-xs text-ink-muted">关闭泛化全库 <code>library.new</code>，仅将收藏剧集更新通过 <code>library.new</code> 发出</div>
          </div>
          <n-switch
            v-model:value="notifPolicy.take_over_system_library_new"
            aria-label="接管系统新媒体通知"
            :disabled="!notifPolicy.enable_notification_enhance"
          />
        </div>
      </div>
    </section>

    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">Webhook 通知规则</h2>
          <p class="admin-section-desc">按事件树与用户/媒体库/设备范围精准推送</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="small" secondary @click="loadAll">刷新</n-button>
          <n-button size="small" type="primary" @click="openCreate">+ 添加通知</n-button>
        </div>
      </div>

      <div v-if="notifPolicy.enable_notification_enhance && notifPolicy.take_over_system_library_new" class="admin-well mb-3 px-3 py-2 text-xs text-ink-secondary border border-[var(--border-strong)]">
        当前已开启「接管系统新媒体通知 (library.new)」，全库普通入库不会推送 <code>library.new</code>，仅收藏剧集更新时会触发。若需所有新媒体入库都推送通知，请在上方关闭该开关并保存。
      </div>

      <div v-if="loading && webhooks.length === 0" class="py-10 text-center text-sm text-ink-muted">
        加载中...
      </div>

      <div v-else-if="webhooks.length === 0" class="py-10 text-center space-y-2">
        <div class="text-sm text-ink-muted">
          暂无 Webhook 通知规则。可对接 MoviePilot 或任意支持 Emby Webhook 协议的接收端。
        </div>
        <div class="text-xs text-ink-muted">
          支持 multipart/form-data（表单 data 字段）与 application/json，按事件树与用户/媒体库/设备范围精准推送。
        </div>
      </div>

      <div v-else class="admin-list">
        <div
          v-for="wh in webhooks"
          :key="wh.id"
          class="admin-row flex-wrap"
        >
          <div class="space-y-1.5 min-w-0 flex-1 basis-full sm:basis-auto">
            <div class="flex items-center flex-wrap gap-2">
              <span class="font-semibold text-ink">{{ wh.name || 'Webhook 通知' }}</span>
              <n-tag size="tiny" :type="wh.enabled ? 'success' : 'default'">
                {{ wh.enabled ? '已启用' : '已停用' }}
              </n-tag>
              <n-tag size="tiny" type="info">{{ wh.content_type }}</n-tag>
              <n-tag size="tiny">已订阅 {{ (wh.events || []).length }} 项事件</n-tag>
              <n-tag v-if="wh.group_by_series" size="tiny" type="default">按剧集分组</n-tag>
            </div>
            <div class="text-xs text-ink-secondary font-mono break-all">
              {{ wh.url }}
            </div>
            <div class="text-xs text-ink-muted flex flex-wrap gap-x-3 gap-y-1">
              <span>用户范围：{{ formatScope(wh.user_ids, userLabelMap) }}</span>
              <span>媒体库范围：{{ formatScope(wh.library_ids, libraryLabelMap) }}</span>
              <span>设备范围：{{ formatScope(wh.device_ids, deviceLabelMap) }}</span>
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-2 max-w-full">
            <n-switch
              :value="wh.enabled"
              size="small"
              :aria-label="'启用通知 ' + (wh.name || wh.url)"
              :loading="togglingId === wh.id"
              @update:value="(val: boolean) => toggleEnabled(wh, val)"
            />
            <n-button
              size="small"
              secondary
              :loading="testingId === wh.id"
              @click="sendQuickTest(wh)"
            >
              测试
            </n-button>
            <n-button size="small" secondary @click="openEdit(wh)">编辑</n-button>
            <n-button size="small" type="error" quaternary @click="removeWebhook(wh)">删除</n-button>
          </div>
        </div>
      </div>
    </section>

    <!-- Create / Edit Webhook Modal (mirrors Emby 4.8+ Notification Editor) -->
    <n-modal
      v-model:show="showEditor"
      preset="card"
      :title="editingId ? '编辑通知' : '添加通知'"
      class="max-w-2xl max-h-[85vh] overflow-y-auto"
      :segmented="{ content: 'soft', footer: 'soft' }"
    >
      <div class="max-h-[72vh] overflow-y-auto pr-1 space-y-5">
        <n-form label-placement="top" size="small" @submit.prevent="saveWebhook">
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <n-form-item label="名称" class="sm:col-span-2">
              <n-input v-model:value="form.name" aria-label="通知名称" placeholder="例如：MoviePilot" />
            </n-form-item>
            <n-form-item label="状态">
              <div class="flex items-center gap-2 h-7">
                <n-switch v-model:value="form.enabled" aria-label="通知状态" />
                <span class="text-xs text-ink-secondary">{{ form.enabled ? '启用' : '停用' }}</span>
              </div>
            </n-form-item>
          </div>

          <n-form-item label="网址" required>
            <div class="w-full space-y-1">
              <n-input
                v-model:value="form.url"
                aria-label="Webhook 网址"
                placeholder="http://192.168.0.186:3000/api/v1/webhook?token=xxx&source=emby"
              />
              <div class="text-xs text-ink-muted">
                Emby Server 将根据以下选定的事件将 POST 请求发送到该网址。
              </div>
            </div>
          </n-form-item>

          <n-form-item label="请求内容类型">
            <n-select v-model:value="form.content_type" aria-label="请求内容类型" :options="contentTypeOptions" />
          </n-form-item>

          <div class="space-y-2.5 mb-5">
            <n-button block secondary @click="openSampleModal">
              查看示例 Webhook 负载
            </n-button>
            <n-button block secondary :loading="testingModal" @click="sendModalTest">
              发送测试通知
            </n-button>
            <div
              v-if="lastTestResult"
              class="admin-well px-3 py-2 text-xs"
              :class="lastTestResult.success
                ? 'bg-[var(--accent-soft)] text-[var(--text-primary)] border border-[var(--border)]'
                : 'bg-[var(--surface-sunken)] text-[var(--text-secondary)] border border-[var(--border-strong)]'"
            >
              <div class="font-semibold">
                {{ lastTestResult.success ? '测试通知发送成功' : '测试通知发送失败' }}
                <span v-if="lastTestResult.status">（HTTP {{ lastTestResult.status }} · {{ lastTestResult.latency_ms }}ms）</span>
              </div>
              <div v-if="lastTestResult.error" class="mt-0.5 break-all">{{ lastTestResult.error }}</div>
              <div v-else-if="lastTestResult.response_body" class="mt-0.5 break-all opacity-80">
                响应：{{ lastTestResult.response_body }}
              </div>
            </div>
          </div>

          <!-- Hierarchical Events Tree -->
          <div class="space-y-4">
            <div class="flex items-center justify-between">
              <div class="text-sm font-bold text-ink">Events</div>
              <div class="flex items-center gap-2">
                <n-button size="tiny" quaternary @click="selectAllEvents(true)">全选</n-button>
                <n-button size="tiny" quaternary @click="selectAllEvents(false)">清空</n-button>
              </div>
            </div>

            <div v-for="cat in catalog" :key="cat.key" class="space-y-2">
              <n-checkbox
                :checked="isCategoryAllChecked(cat)"
                :indeterminate="isCategoryIndeterminate(cat)"
                @update:checked="(checked: boolean) => toggleCategory(cat, checked)"
              >
                <span class="font-semibold text-ink">{{ cat.label }}</span>
              </n-checkbox>

              <div class="pl-6 space-y-1.5 flex flex-col">
                <n-checkbox
                  v-for="ev in cat.events"
                  :key="ev.key"
                  :checked="form.events.includes(ev.key)"
                  @update:checked="(checked: boolean) => toggleEvent(ev.key, checked)"
                >
                  {{ ev.label }}
                </n-checkbox>

                <div v-if="cat.has_group_option" class="pt-2">
                  <n-checkbox v-model:checked="form.group_by_series">
                    按剧集和专辑对通知进行分组
                  </n-checkbox>
                </div>
              </div>
            </div>
          </div>

          <!-- Scope Filters -->
          <div class="pt-5 space-y-3 border-t border-[var(--border)] mt-5">
            <n-form-item label="将用户事件限制为">
              <n-select
                v-model:value="form.user_ids"
                multiple
                clearable
                aria-label="将用户事件限制为"
                :options="userOptions"
                placeholder="全部"
              />
            </n-form-item>

            <n-form-item label="将媒体库事件限制为">
              <div class="w-full space-y-1">
                <n-select
                  v-model:value="form.library_ids"
                  multiple
                  clearable
                  aria-label="将媒体库事件限制为"
                  :options="libraryOptions"
                  placeholder="全部"
                />
                <div class="text-xs text-ink-muted">
                  留空表示全部媒体库；指定后同时作用于媒体库新增/移除及播放、收藏、已播等关联媒体条目的事件。
                </div>
              </div>
            </n-form-item>

            <n-form-item label="将设备事件限制为">
              <n-select
                v-model:value="form.device_ids"
                multiple
                clearable
                aria-label="将设备事件限制为"
                :options="deviceOptions"
                placeholder="全部"
              />
            </n-form-item>
          </div>
        </n-form>
      </div>

      <template #footer>
        <div class="flex items-center justify-end gap-2">
          <n-button secondary @click="showEditor = false">取消</n-button>
          <n-button type="primary" :loading="saving" @click="saveWebhook">保存</n-button>
        </div>
      </template>
    </n-modal>

    <!-- Sample Webhook Payload Modal -->
    <n-modal
      v-model:show="showSampleModal"
      preset="card"
      title="示例 Webhook 负载"
      class="max-w-2xl max-h-[85vh] overflow-y-auto"
    >
      <div class="space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <n-select
            v-model:value="selectedSampleKey"
            aria-label="选择示例负载事件"
            :options="sampleOptions"
            size="small"
            class="flex-1 min-w-[220px]"
          />
          <n-button size="small" secondary @click="copySampleJSON">复制 JSON</n-button>
        </div>
        <div class="text-xs text-ink-muted">
          当请求内容类型为 <code class="font-mono">multipart/form-data</code> 时，下方 JSON 会放在表单字段 <code class="font-mono">data</code> 中发送；为 <code class="font-mono">application/json</code> 时直接作为请求体发送。
        </div>
        <pre class="admin-well p-3 text-xs font-mono overflow-auto max-h-[55vh] text-ink-secondary whitespace-pre-wrap break-all">{{ currentSampleJSON }}</pre>
      </div>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  NButton, NCheckbox, NForm, NFormItem, NInput, NModal, NSelect, NSwitch, NTag, useMessage,
} from 'naive-ui'
import { apiFetch, getEnhanceConfig, patchEnhanceConfig } from '../api/client'
import { useConfirm } from '../composables/useConfirm'

interface EventMeta {
  key: string
  wire_event: string
  label: string
}

interface EventCategory {
  key: string
  label: string
  has_group_option?: boolean
  events: EventMeta[]
}

interface WebhookItem {
  id: string
  name: string
  url: string
  content_type: string
  enabled: boolean
  events: string[]
  group_by_series: boolean
  user_ids: string[]
  library_ids: string[]
  device_ids: string[]
}

const props = defineProps<{
  libraries?: any[]
}>()

const message = useMessage()
const { confirmAction } = useConfirm()
const loading = ref(false)
const saving = ref(false)
const testingModal = ref(false)
const testingId = ref('')
const togglingId = ref('')

const webhooks = ref<WebhookItem[]>([])
const catalog = ref<EventCategory[]>([])
const localLibraries = ref<any[]>([])
const users = ref<any[]>([])
const devices = ref<any[]>([])

const showEditor = ref(false)
const editingId = ref('')
const lastTestResult = ref<any>(null)

const showSampleModal = ref(false)
const samples = ref<any[]>([])
const selectedSampleKey = ref('')

const savingNotifPolicy = ref(false)
const notifPolicy = reactive({
  enable_notification_enhance: true,
  take_over_system_library_new: false,
})

async function loadNotifPolicy() {
  try {
    const cfg = await getEnhanceConfig()
    notifPolicy.enable_notification_enhance = cfg.enable_notification_enhance !== false
    notifPolicy.take_over_system_library_new = Boolean(cfg.take_over_system_library_new)
  } catch {
    // ignore
  }
}

async function saveNotifPolicy() {
  savingNotifPolicy.value = true
  try {
    const saved = await patchEnhanceConfig({
      enable_notification_enhance: notifPolicy.enable_notification_enhance,
      take_over_system_library_new: notifPolicy.take_over_system_library_new,
    })
    notifPolicy.enable_notification_enhance = saved.enable_notification_enhance !== false
    notifPolicy.take_over_system_library_new = Boolean(saved.take_over_system_library_new)
    message.success('通知增强策略已保存')
  } catch (e: any) {
    message.error(e.message || '保存通知策略失败')
  } finally {
    savingNotifPolicy.value = false
  }
}

const contentTypeOptions = [
  { label: 'multipart/form-data', value: 'multipart/form-data' },
  { label: 'application/json', value: 'application/json' },
]

const defaultRecommendedEvents = [
  'library.new',
  'library.deleted',
  'playback.start',
  'playback.pause',
  'playback.unpause',
  'playback.stop',
  'item.favorite.add',
  'item.favorite.remove',
  'item.markplayed',
  'item.markunplayed',
  'user.authenticated',
  'user.authenticationfailed',
]

const form = reactive({
  name: '',
  url: '',
  content_type: 'multipart/form-data',
  enabled: true,
  events: [] as string[],
  group_by_series: true,
  user_ids: [] as string[],
  library_ids: [] as string[],
  device_ids: [] as string[],
})

const effectiveLibraries = computed(() =>
  props.libraries && props.libraries.length > 0 ? props.libraries : localLibraries.value,
)

const userOptions = computed(() =>
  users.value.map((u) => ({
    label: u.display_name && u.display_name !== u.username ? `${u.username} (${u.display_name})` : u.username,
    value: u.id,
  })),
)

const libraryOptions = computed(() =>
  effectiveLibraries.value.map((l) => ({
    label: l.name,
    value: l.id,
  })),
)

const deviceOptions = computed(() => {
  const seen = new Map<string, string>()
  for (const d of devices.value) {
    if (!d?.device_id || seen.has(d.device_id)) continue
    const labelParts = [d.device_name || d.device_id]
    if (d.client) labelParts.push(d.client)
    seen.set(d.device_id, labelParts.join(' · '))
  }
  return Array.from(seen.entries()).map(([value, label]) => ({ value, label }))
})

const userLabelMap = computed(() => new Map(userOptions.value.map((o) => [o.value, o.label])))
const libraryLabelMap = computed(() => new Map(libraryOptions.value.map((o) => [o.value, o.label])))
const deviceLabelMap = computed(() => new Map(deviceOptions.value.map((o) => [o.value, o.label])))

const sampleOptions = computed(() =>
  samples.value.map((s) => ({ label: s.label, value: s.key })),
)

const currentSampleJSON = computed(() => {
  const hit = samples.value.find((s) => s.key === selectedSampleKey.value) || samples.value[0]
  if (!hit) return '{}'
  return JSON.stringify(hit.payload, null, 2)
})

function formatScope(ids: string[] | undefined, map: Map<string, string>): string {
  if (!ids || ids.length === 0) return '全部'
  return ids.map((id) => map.get(id) || id).join(' / ')
}

function isCategoryAllChecked(cat: EventCategory): boolean {
  return cat.events.length > 0 && cat.events.every((ev) => form.events.includes(ev.key))
}

function isCategoryIndeterminate(cat: EventCategory): boolean {
  const count = cat.events.filter((ev) => form.events.includes(ev.key)).length
  return count > 0 && count < cat.events.length
}

function toggleCategory(cat: EventCategory, checked: boolean) {
  const set = new Set(form.events)
  for (const ev of cat.events) {
    if (checked) set.add(ev.key)
    else set.delete(ev.key)
  }
  form.events = Array.from(set)
}

function toggleEvent(key: string, checked: boolean) {
  const set = new Set(form.events)
  if (checked) set.add(key)
  else set.delete(key)
  form.events = Array.from(set)
}

function selectAllEvents(checked: boolean) {
  if (!checked) {
    form.events = []
    return
  }
  const all: string[] = []
  for (const cat of catalog.value) {
    for (const ev of cat.events) {
      all.push(ev.key)
    }
  }
  form.events = all
}

async function loadAll() {
  loading.value = true
  try {
    const [whRes, uRes, dRes, lRes] = await Promise.all([
      apiFetch('/api/admin/webhooks'),
      apiFetch('/api/admin/users'),
      apiFetch('/api/admin/devices'),
      props.libraries && props.libraries.length > 0
        ? Promise.resolve({ items: props.libraries })
        : apiFetch('/api/admin/libraries'),
    ])
    webhooks.value = whRes.items || []
    catalog.value = whRes.catalog || []
    users.value = uRes.items || []
    devices.value = dRes.items || []
    if (lRes?.items) localLibraries.value = lRes.items
  } catch (e: any) {
    message.error(e.message || '加载 Webhook 配置失败')
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editingId.value = ''
  lastTestResult.value = null
  form.name = ''
  form.url = ''
  form.content_type = 'multipart/form-data'
  form.enabled = true
  form.events = [...defaultRecommendedEvents]
  form.group_by_series = true
  form.user_ids = []
  form.library_ids = []
  form.device_ids = []
  showEditor.value = true
}

function openEdit(wh: WebhookItem) {
  editingId.value = wh.id
  lastTestResult.value = null
  form.name = wh.name || ''
  form.url = wh.url || ''
  form.content_type = wh.content_type || 'multipart/form-data'
  form.enabled = Boolean(wh.enabled)
  form.events = [...(wh.events || [])]
  form.group_by_series = Boolean(wh.group_by_series)
  form.user_ids = [...(wh.user_ids || [])]
  form.library_ids = [...(wh.library_ids || [])]
  form.device_ids = [...(wh.device_ids || [])]
  showEditor.value = true
}

async function saveWebhook() {
  const trimmedUrl = form.url.trim()
  if (!trimmedUrl) {
    message.warning('请先填写 Webhook 网址')
    return
  }
  saving.value = true
  try {
    const payload = {
      name: form.name.trim(),
      url: trimmedUrl,
      content_type: form.content_type,
      enabled: form.enabled,
      events: form.events,
      group_by_series: form.group_by_series,
      user_ids: form.user_ids,
      library_ids: form.library_ids,
      device_ids: form.device_ids,
    }
    if (editingId.value) {
      await apiFetch(`/api/admin/webhooks/${editingId.value}`, {
        method: 'PUT',
        body: JSON.stringify(payload),
      })
      message.success('Webhook 通知已更新')
    } else {
      await apiFetch('/api/admin/webhooks', {
        method: 'POST',
        body: JSON.stringify(payload),
      })
      message.success('Webhook 通知已添加')
    }
    showEditor.value = false
    await loadAll()
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

async function toggleEnabled(wh: WebhookItem, enabled: boolean) {
  togglingId.value = wh.id
  try {
    await apiFetch(`/api/admin/webhooks/${wh.id}`, {
      method: 'PUT',
      body: JSON.stringify({
        name: wh.name,
        url: wh.url,
        content_type: wh.content_type,
        enabled,
        events: wh.events,
        group_by_series: wh.group_by_series,
        user_ids: wh.user_ids,
        library_ids: wh.library_ids,
        device_ids: wh.device_ids,
      }),
    })
    wh.enabled = enabled
    message.success(enabled ? '已启用该通知' : '已停用该通知')
  } catch (e: any) {
    message.error(e.message || '切换状态失败')
  } finally {
    togglingId.value = ''
  }
}

async function removeWebhook(wh: WebhookItem) {
  const ok = await confirmAction({
    title: '删除通知',
    content: `将删除通知「${wh.name || wh.url}」，该通知不再触发。`,
    positiveText: '删除',
  })
  if (!ok) return
  try {
    await apiFetch(`/api/admin/webhooks/${wh.id}`, { method: 'DELETE' })
    message.success('已删除通知')
    await loadAll()
  } catch (e: any) {
    message.error(e.message || '删除失败')
  }
}

async function sendQuickTest(wh: WebhookItem) {
  testingId.value = wh.id
  try {
    const res = await apiFetch('/api/admin/webhooks/test', {
      method: 'POST',
      body: JSON.stringify({ id: wh.id }),
    })
    if (res.success) {
      message.success(`测试通知已送达（HTTP ${res.status_code} · ${res.latency_ms}ms）`)
    } else {
      message.error(`测试通知失败：${res.error || res.status || '未知错误'}`)
    }
  } catch (e: any) {
    message.error(e.message || '发送测试通知失败')
  } finally {
    testingId.value = ''
  }
}

async function sendModalTest() {
  if (!form.url.trim()) {
    message.warning('请先填写 Webhook 网址')
    return
  }
  testingModal.value = true
  lastTestResult.value = null
  try {
    const res = await apiFetch('/api/admin/webhooks/test', {
      method: 'POST',
      body: JSON.stringify({
        url: form.url.trim(),
        content_type: form.content_type,
      }),
    })
    lastTestResult.value = res
    if (res.success) {
      message.success(`测试通知发送成功（HTTP ${res.status_code}）`)
    } else {
      message.error(`测试通知失败：${res.error || res.status}`)
    }
  } catch (e: any) {
    message.error(e.message || '发送测试通知失败')
  } finally {
    testingModal.value = false
  }
}

async function openSampleModal() {
  showSampleModal.value = true
  if (samples.value.length > 0) return
  try {
    const res = await apiFetch('/api/admin/webhooks/samples')
    samples.value = res.items || []
    if (samples.value.length > 0 && !selectedSampleKey.value) {
      selectedSampleKey.value = samples.value[0].key
    }
  } catch (e: any) {
    message.error(e.message || '加载示例负载失败')
  }
}

async function copySampleJSON() {
  try {
    await navigator.clipboard.writeText(currentSampleJSON.value)
    message.success('已复制示例负载 JSON')
  } catch {
    message.warning('当前浏览器不支持自动复制，请手动选中复制')
  }
}

defineExpose({ loadAll })

onMounted(() => {
  loadAll()
  loadNotifPolicy()
})
</script>
