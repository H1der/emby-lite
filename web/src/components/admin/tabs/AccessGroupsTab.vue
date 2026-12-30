<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">权限组模板</h2>
        <p class="admin-section-desc">播放/下载许可、隐藏库权限、设备上限与并发流模板</p>
      </div>
      <div class="admin-section-actions">
        <n-button size="tiny" type="primary" @click="openCreateGroup">+ 新建权限组</n-button>
      </div>
    </div>
    <div v-if="groups.length === 0" class="py-8 text-center text-sm text-ink-muted">
      暂无权限组模板
    </div>
    <div v-else class="grid grid-cols-1 md:grid-cols-2 gap-3">
      <div
        v-for="g in groups"
        :key="g.id"
        class="admin-tile admin-tile-hover p-3.5 flex items-start justify-between gap-3"
      >
        <div class="space-y-1 min-w-0">
          <div class="font-semibold text-ink">{{ g.name }}</div>
          <div class="text-xs text-ink-muted">{{ g.description || '无描述' }}</div>
          <div class="flex flex-wrap gap-1.5 pt-1">
            <n-tag size="tiny" :type="g.allow_playback ? 'success' : 'error'">
              {{ g.allow_playback ? '允许播放' : '禁播' }}
            </n-tag>
            <n-tag size="tiny" :type="g.allow_download ? 'info' : 'default'">
              {{ g.allow_download ? '允许下载' : '禁下载' }}
            </n-tag>
            <n-tag size="tiny">设备上限 {{ g.max_devices || '不限' }}</n-tag>
            <n-tag size="tiny">并发播放 {{ g.max_concurrent_streams || '不限' }}</n-tag>
          </div>
        </div>
        <div class="flex items-center gap-1 shrink-0">
          <n-button size="tiny" secondary @click="openEditGroup(g)">编辑</n-button>
          <n-button size="tiny" type="error" quaternary @click="deleteGroup(g.id)">删除</n-button>
        </div>
      </div>
    </div>

    <!-- Permission Group Modal -->
    <n-modal
      v-model:show="showGroupModal"
      preset="card"
      :title="editingGroupId ? '编辑权限组' : '新建权限组'"
      class="max-w-lg max-h-[85vh] overflow-y-auto"
    >
      <n-form label-placement="top" size="small" @submit.prevent="saveGroup">
        <n-form-item label="权限组名称">
          <n-input v-model:value="groupForm.name" aria-label="权限组名称" />
        </n-form-item>
        <n-form-item label="描述">
          <n-input v-model:value="groupForm.description" aria-label="权限组描述" />
        </n-form-item>
        <div class="grid grid-cols-2 gap-3">
          <n-form-item label="最大设备数（0 表示不限）">
            <n-input-number v-model:value="groupForm.max_devices" aria-label="最大设备数" :min="0" class="w-full" />
          </n-form-item>
          <n-form-item label="同时播放流上限（0 不限）">
            <n-input-number
              v-model:value="groupForm.max_concurrent_streams"
              aria-label="同时播放流上限"
              :min="0"
              class="w-full"
            />
          </n-form-item>
        </div>
        <n-form-item label="组级可见媒体库白名单（留空默认全部非隐藏库）">
          <n-select
            v-model:value="groupForm.library_ids"
            multiple
            aria-label="组级可见媒体库白名单"
            :options="libraryOptions"
          />
        </n-form-item>
        <div class="flex flex-wrap gap-4 mb-4">
          <n-checkbox v-model:checked="groupForm.allow_playback">允许播放</n-checkbox>
          <n-checkbox v-model:checked="groupForm.allow_download">允许下载</n-checkbox>
          <n-checkbox v-model:checked="groupForm.can_view_hidden">可查看隐藏库</n-checkbox>
        </div>
        <n-button type="primary" block attr-type="submit">保存权限组</n-button>
      </n-form>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import {
  NButton, NCheckbox, NForm, NFormItem, NInput, NInputNumber, NModal, NSelect, NTag, useMessage,
} from 'naive-ui'
import { apiFetch } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'
import { useAdminData } from '../../../composables/useAdminData'

const message = useMessage()
const { confirmAction } = useConfirm()
const { libraryOptions, permissionGroups } = useAdminData()

const groups = ref<any[]>([])
const showGroupModal = ref(false)
const editingGroupId = ref('')
const groupForm = reactive({
  name: '',
  description: '',
  allow_playback: true,
  allow_download: false,
  max_devices: 5,
  max_concurrent_streams: 3,
  can_view_hidden: false,
  library_ids: [] as string[],
})

async function load() {
  const g = await apiFetch('/api/admin/permission-groups')
  groups.value = g.items || []
  permissionGroups.value = groups.value
}

function openCreateGroup() {
  editingGroupId.value = ''
  groupForm.name = ''
  groupForm.description = ''
  groupForm.allow_playback = true
  groupForm.allow_download = false
  groupForm.max_devices = 5
  groupForm.max_concurrent_streams = 3
  groupForm.can_view_hidden = false
  groupForm.library_ids = []
  showGroupModal.value = true
}

function openEditGroup(g: any) {
  editingGroupId.value = g.id
  groupForm.name = g.name || ''
  groupForm.description = g.description || ''
  groupForm.allow_playback = Boolean(g.allow_playback)
  groupForm.allow_download = Boolean(g.allow_download)
  groupForm.max_devices = g.max_devices || 0
  groupForm.max_concurrent_streams = g.max_concurrent_streams || 0
  groupForm.can_view_hidden = Boolean(g.can_view_hidden)
  groupForm.library_ids = [...(g.library_ids || [])]
  showGroupModal.value = true
}

async function saveGroup() {
  if (!groupForm.name.trim()) {
    message.warning('请输入权限组名称')
    return
  }
  if (editingGroupId.value) {
    await apiFetch(`/api/admin/permission-groups/${editingGroupId.value}`, { method: 'PUT', body: JSON.stringify(groupForm) })
    message.success('权限组已更新')
  } else {
    await apiFetch('/api/admin/permission-groups', { method: 'POST', body: JSON.stringify(groupForm) })
    message.success('权限组已创建')
  }
  showGroupModal.value = false
  await load()
}

async function deleteGroup(id: string) {
  const g = groups.value.find((x: any) => x.id === id)
  const ok = await confirmAction({
    title: '删除权限组',
    content: `将删除权限组「${g?.name || id}」，组内用户会回退到默认权限。`,
    positiveText: '删除',
  })
  if (!ok) return
  await apiFetch(`/api/admin/permission-groups/${id}`, { method: 'DELETE' })
  message.success('权限组已删除')
  await load()
}

defineExpose({ load })
onMounted(load)
</script>
