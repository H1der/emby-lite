<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">用户账号</h2>
        <p class="admin-section-desc">管理账号、可见库权限、下载许可与主屏幕展示</p>
      </div>
      <div class="admin-section-actions">
        <n-button type="primary" size="small" @click="openCreateUser">+ 新建用户</n-button>
      </div>
    </div>
    <div class="admin-list">
      <div v-for="u in users" :key="u.id" class="admin-row flex-wrap">
        <div class="min-w-0 basis-full sm:basis-auto sm:flex-1">
          <div class="font-semibold text-ink flex items-center gap-1.5 flex-wrap">
            <span class="break-all">{{ u.username }}</span>
            <n-tag v-if="u.is_admin" size="tiny" type="success">管理员</n-tag>
            <n-tag v-if="u.can_download" size="tiny" type="info">允许下载</n-tag>
            <n-tag v-if="u.disabled" size="tiny" type="error">已禁用</n-tag>
          </div>
          <div class="text-xs text-ink-muted mt-1">
            可见库：{{ u.is_admin ? '全部' : (u.library_ids?.length ? `${u.library_ids.length} 个指定库` : '默认非隐藏库') }}
          </div>
        </div>
        <div class="flex flex-wrap items-center gap-2 max-w-full">
          <n-button size="small" secondary @click="openUserHomeSettings(u)">
            主屏幕设置
          </n-button>
          <n-button v-if="!u.is_primary_admin" size="small" secondary @click="openEditUser(u)">
            编辑权限
          </n-button>
          <n-button v-if="!u.is_primary_admin" size="small" secondary @click="toggleDownload(u)">
            {{ u.can_download ? '关闭下载' : '开启下载' }}
          </n-button>
          <n-button
            v-if="!u.is_primary_admin"
            size="small"
            type="error"
            quaternary
            :aria-label="'删除用户 ' + u.username"
            @click="deleteUser(u.id)"
          >
            删除
          </n-button>
        </div>
      </div>
    </div>

    <n-modal v-model:show="showUserModal" preset="card" :title="editingUserId ? '编辑用户权限' : '新建用户'" class="max-w-md">
      <n-form @submit.prevent="saveUser">
        <n-form-item label="用户名">
          <n-input v-model:value="userForm.username" :disabled="Boolean(editingUserId)" />
        </n-form-item>
        <n-form-item :label="editingUserId ? '重置密码（留空不修改）' : '密码'">
          <n-input v-model:value="userForm.password" type="password" show-password-on="click" />
        </n-form-item>
        <n-form-item label="所属权限组">
          <n-select v-model:value="userForm.permission_group_id" clearable :options="groupOptions" placeholder="默认策略" />
        </n-form-item>
        <n-form-item label="用户独立可见库白名单（留空继承权限组）">
          <n-select v-model:value="userForm.library_ids" multiple :options="libraryOptions" />
        </n-form-item>
        <n-form-item label="权限开关">
          <div class="flex flex-wrap gap-4">
            <n-checkbox v-model:checked="userForm.is_admin">管理员</n-checkbox>
            <n-checkbox v-model:checked="userForm.can_download">允许媒体下载</n-checkbox>
            <n-checkbox v-if="editingUserId" v-model:checked="userForm.disabled">禁用账号</n-checkbox>
          </div>
        </n-form-item>
        <n-button type="primary" block attr-type="submit">{{ editingUserId ? '保存修改' : '创建用户' }}</n-button>
      </n-form>
    </n-modal>

    <HomeScreenSettingsModal
      v-model:show="showUserHomeSettings"
      :user-id="homeSettingsUser?.id"
      :username="homeSettingsUser?.username"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { apiFetch } from '../../../api/client'
import { useConfirm } from '../../../composables/useConfirm'
import { useAdminData } from '../../../composables/useAdminData'
import HomeScreenSettingsModal from '../../HomeScreenSettingsModal.vue'

const message = useMessage()
const { confirmCatastrophic } = useConfirm()
const { users, permissionGroups, libraryOptions, loadUsersTab } = useAdminData()

const showUserModal = ref(false)
const showUserHomeSettings = ref(false)
const homeSettingsUser = ref<{ id: string; username: string } | null>(null)
const editingUserId = ref('')
const userForm = reactive({
  username: '',
  password: '',
  is_admin: false,
  can_download: false,
  disabled: false,
  permission_group_id: null as string | null,
  library_ids: [] as string[],
})
const groupOptions = computed(() => permissionGroups.value.map((g) => ({ label: g.name, value: g.id })))

function openCreateUser() {
  editingUserId.value = ''
  userForm.username = ''
  userForm.password = ''
  userForm.is_admin = false
  userForm.can_download = false
  userForm.disabled = false
  userForm.permission_group_id = null
  userForm.library_ids = []
  showUserModal.value = true
}

function openEditUser(u: any) {
  editingUserId.value = u.id
  userForm.username = u.username
  userForm.password = ''
  userForm.is_admin = Boolean(u.is_admin)
  userForm.can_download = Boolean(u.can_download)
  userForm.disabled = Boolean(u.disabled)
  userForm.permission_group_id = u.permission_group_id || null
  userForm.library_ids = [...(u.library_ids || [])]
  showUserModal.value = true
}

async function saveUser() {
  if (editingUserId.value) {
    await apiFetch(`/api/admin/users/${editingUserId.value}`, {
      method: 'PUT',
      body: JSON.stringify({
        password: userForm.password,
        is_admin: userForm.is_admin,
        can_download: userForm.can_download,
        disabled: userForm.disabled,
        permission_group_id: userForm.permission_group_id || '',
        library_ids: userForm.library_ids,
        update_libraries: true,
      }),
    })
    editingUserId.value = ''
    showUserModal.value = false
    message.success('用户权限已更新')
    await loadUsersTab()
    return
  }
  if (!userForm.username.trim() || userForm.password.length < 4) {
    message.warning('请填写用户名且密码至少 4 位')
    return
  }
  await apiFetch('/api/admin/users', {
    method: 'POST',
    body: JSON.stringify({
      username: userForm.username.trim(),
      password: userForm.password,
      is_admin: userForm.is_admin,
      can_download: userForm.can_download,
      permission_group_id: userForm.permission_group_id || '',
      library_ids: userForm.library_ids,
    }),
  })
  showUserModal.value = false
  userForm.username = ''
  userForm.password = ''
  userForm.library_ids = []
  message.success('用户已创建')
  await loadUsersTab()
}

async function toggleDownload(u: any) {
  await apiFetch(`/api/admin/users/${u.id}`, { method: 'PUT', body: JSON.stringify({ can_download: !u.can_download }) })
  message.success('权限已更新')
  await loadUsersTab()
}

async function deleteUser(id: string) {
  const u = users.value.find((x) => x.id === id)
  const ok = await confirmCatastrophic({
    title: '删除用户',
    content: `将删除用户「${u?.name || id}」及其观看进度、收藏与设备记录。此操作不可撤销。`,
    positiveText: '确认删除用户',
  })
  if (!ok) return
  await apiFetch(`/api/admin/users/${id}`, { method: 'DELETE' })
  message.success('用户已删除')
  await loadUsersTab()
}

function openUserHomeSettings(u: any) {
  homeSettingsUser.value = { id: u.id, username: u.username }
  showUserHomeSettings.value = true
}
</script>
