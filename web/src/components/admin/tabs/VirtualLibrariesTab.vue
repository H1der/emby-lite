<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">虚拟库 / 组合库</h2>
        <p class="admin-section-desc">按类型、评分、年份与多库组合动态聚合展示，并同步呈现在 Emby 客户端</p>
      </div>
      <div class="admin-section-actions">
        <n-button size="tiny" type="primary" @click="openCreateVLib">+ 新建虚拟库</n-button>
      </div>
    </div>
    <div v-if="vlibs.length === 0" class="py-8 text-center text-sm text-ink-muted">
      暂无虚拟库（可按类型、评分、年份、多库组合动态聚合展示，并同步呈现在 Emby 客户端）
    </div>
    <div v-else class="admin-list">
      <div
        v-for="vl in vlibs"
        :key="vl.id"
        class="admin-row flex-wrap"
      >
        <div class="min-w-0 basis-full sm:basis-auto sm:flex-1">
          <div class="font-semibold text-ink">
            {{ vl.name }}
            <n-tag size="tiny" :type="vl.enabled ? 'success' : 'default'" class="ml-1.5">
              {{ vl.enabled ? '启用' : '停用' }}
            </n-tag>
          </div>
          <div class="text-xs text-ink-muted mt-0.5 truncate">
            类型：{{ (vl.rule?.genres || []).join('/') || '不限' }} ·
            最低评分：{{ vl.rule?.min_rating || '不限' }} ·
            年份：{{ vl.rule?.min_year || '*' }}–{{ vl.rule?.max_year || '*' }}
          </div>
        </div>
        <div class="flex flex-wrap items-center gap-1.5 max-w-full">
          <n-button size="tiny" secondary @click="generateCover(vl.id)">拼贴封面</n-button>
          <n-button size="tiny" secondary @click="openEditVLib(vl)">编辑</n-button>
          <n-button size="tiny" type="error" quaternary @click="deleteVLib(vl.id)">删除</n-button>
        </div>
      </div>
    </div>

    <!-- Virtual Library Modal -->
    <n-modal
      v-model:show="showVLibModal"
      preset="card"
      :title="editingVLibId ? '编辑虚拟库' : '新建虚拟库'"
      class="max-w-lg max-h-[85vh] overflow-y-auto"
    >
      <n-form label-placement="top" size="small" @submit.prevent="saveVLib">
        <n-form-item label="虚拟库名称">
          <n-input v-model:value="vlibForm.name" aria-label="虚拟库名称" placeholder="例如：高分科幻 / 豆瓣精选" />
        </n-form-item>
        <n-form-item label="来源物理库（不选表示全部可见库）">
          <n-select v-model:value="vlibForm.library_ids" multiple aria-label="来源物理库" :options="libraryOptions" />
        </n-form-item>
        <div class="grid grid-cols-2 gap-3">
          <n-form-item label="条目类型">
            <n-select v-model:value="vlibForm.item_types" multiple aria-label="条目类型" :options="typeOptions" />
          </n-form-item>
          <n-form-item label="类型筛选（逗号分隔）">
            <n-input v-model:value="vlibForm.genresText" aria-label="类型筛选（逗号分隔）" placeholder="科幻, 悬疑" />
          </n-form-item>
          <n-form-item label="最低评分">
            <n-input-number
              v-model:value="vlibForm.min_rating"
              aria-label="最低评分"
              :min="0"
              :max="10"
              :step="0.5"
              class="w-full"
            />
          </n-form-item>
          <n-form-item label="默认排序">
            <n-select v-model:value="vlibForm.sort_by" aria-label="默认排序" :options="sortOptions" />
          </n-form-item>
          <n-form-item label="起始年份">
            <n-input-number v-model:value="vlibForm.min_year" aria-label="起始年份" :min="0" :max="2100" class="w-full" />
          </n-form-item>
          <n-form-item label="截止年份">
            <n-input-number v-model:value="vlibForm.max_year" aria-label="截止年份" :min="0" :max="2100" class="w-full" />
          </n-form-item>
        </div>
        <n-form-item>
          <n-checkbox v-model:checked="vlibForm.enabled">在首页与 Emby 客户端中启用</n-checkbox>
        </n-form-item>
        <n-button type="primary" block attr-type="submit">保存虚拟库</n-button>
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
const { libraryOptions } = useAdminData()

const vlibs = ref<any[]>([])
const showVLibModal = ref(false)
const editingVLibId = ref('')
const vlibForm = reactive({
  name: '',
  library_ids: [] as string[],
  item_types: [] as string[],
  genresText: '',
  min_rating: 0,
  min_year: 0,
  max_year: 0,
  sort_by: 'DateCreated',
  enabled: true,
})

const typeOptions = [
  { label: '电影 (Movie)', value: 'Movie' },
  { label: '剧集 (Series)', value: 'Series' },
]
const sortOptions = [
  { label: '最近添加', value: 'DateCreated' },
  { label: '评分最高', value: 'CommunityRating' },
  { label: '按年份', value: 'ProductionYear' },
  { label: '按名称', value: 'SortName' },
]

async function load() {
  const vl = await apiFetch('/api/admin/virtual-libraries')
  vlibs.value = vl.items || []
}

function openCreateVLib() {
  editingVLibId.value = ''
  vlibForm.name = ''
  vlibForm.library_ids = []
  vlibForm.item_types = []
  vlibForm.genresText = ''
  vlibForm.min_rating = 0
  vlibForm.min_year = 0
  vlibForm.max_year = 0
  vlibForm.sort_by = 'DateCreated'
  vlibForm.enabled = true
  showVLibModal.value = true
}

function openEditVLib(vl: any) {
  editingVLibId.value = vl.id
  vlibForm.name = vl.name || ''
  vlibForm.library_ids = [...(vl.rule?.library_ids || [])]
  vlibForm.item_types = [...(vl.rule?.item_types || [])]
  vlibForm.genresText = (vl.rule?.genres || []).join(', ')
  vlibForm.min_rating = vl.rule?.min_rating || 0
  vlibForm.min_year = vl.rule?.min_year || 0
  vlibForm.max_year = vl.rule?.max_year || 0
  vlibForm.sort_by = vl.rule?.sort_by || 'DateCreated'
  vlibForm.enabled = Boolean(vl.enabled)
  showVLibModal.value = true
}

async function saveVLib() {
  if (!vlibForm.name.trim()) {
    message.warning('请输入虚拟库名称')
    return
  }
  const genres = vlibForm.genresText.split(/[,，]/).map((s) => s.trim()).filter(Boolean)
  const payload = {
    name: vlibForm.name.trim(),
    enabled: vlibForm.enabled,
    rule: {
      library_ids: vlibForm.library_ids,
      item_types: vlibForm.item_types,
      genres,
      min_rating: vlibForm.min_rating || 0,
      min_year: vlibForm.min_year || 0,
      max_year: vlibForm.max_year || 0,
      sort_by: vlibForm.sort_by,
    },
  }
  if (editingVLibId.value) {
    await apiFetch(`/api/admin/virtual-libraries/${editingVLibId.value}`, { method: 'PUT', body: JSON.stringify(payload) })
    message.success('虚拟库已更新')
  } else {
    await apiFetch('/api/admin/virtual-libraries', { method: 'POST', body: JSON.stringify(payload) })
    message.success('虚拟库已创建')
  }
  showVLibModal.value = false
  await load()
}

async function deleteVLib(id: string) {
  const vl = vlibs.value.find((x: any) => x.id === id)
  const ok = await confirmAction({
    title: '删除虚拟库',
    content: `将删除虚拟库「${vl?.name || id}」。仅移除聚合视图，源媒体库与文件不受影响。`,
    positiveText: '删除',
  })
  if (!ok) return
  await apiFetch(`/api/admin/virtual-libraries/${id}`, { method: 'DELETE' })
  message.success('虚拟库已删除')
  await load()
}

async function generateCover(id: string) {
  const res = await apiFetch(`/api/admin/libraries/${id}/cover/generate`, { method: 'POST' })
  message.success(`拼贴封面已生成（使用了 ${res.poster_count ?? 0} 张海报）`)
  await load()
}

defineExpose({ load })
onMounted(load)
</script>
