<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">从旧 Emby 完整迁移</h2>
        <p class="admin-section-desc">媒体库 / 元数据 / 演职人员 / 用户 / 观看进度</p>
      </div>
    </div>
      <div class="text-xs text-ink-muted mb-3">
        纯 Go 只读读取原 Emby 配置目录，自动识别 <code>root/default</code>（媒体库）、<code>data/library.db</code>（影视元数据）与 <code>data/users.db</code>（用户与观看记录）。
      </div>
      <n-form label-placement="top" size="small">
        <n-form-item label="原 Emby 配置根目录（推荐，自动识别下方所有文件）">
          <div class="flex gap-2 w-full">
            <n-input
              v-model:value="migForm.emby_config_dir"
              aria-label="原 Emby 配置根目录"
              placeholder="例如：/emby-config 或 D:\emby\programdata"
            />
            <n-button secondary @click="openPicker('config')">选择目录</n-button>
          </div>
        </n-form-item>

        <!-- Import Scope Toggles -->
        <n-form-item label="迁移内容">
          <div class="flex flex-wrap gap-x-4 gap-y-1.5">
            <n-checkbox v-model:checked="migForm.import_libraries">媒体库定义</n-checkbox>
            <n-checkbox v-model:checked="migForm.import_items">影视元数据、演职人员与源路径</n-checkbox>
            <n-checkbox v-model:checked="migForm.import_users">用户账号</n-checkbox>
            <n-checkbox v-model:checked="migForm.import_watch">观看进度与收藏</n-checkbox>
          </div>
        </n-form-item>

        <!-- Path Prefix Mappings -->
        <n-form-item label="路径前缀映射（旧 Emby 路径 → 本机/容器新路径，可选）">
          <div class="w-full space-y-2">
            <div
              v-for="(m, idx) in migForm.path_mappings"
              :key="idx"
              class="flex items-center gap-1.5"
            >
              <n-input v-model:value="m.from" size="small" aria-label="旧路径前缀" placeholder="旧路径前缀，如 /mnt/old" />
              <span class="text-ink-muted text-xs shrink-0">→</span>
              <n-input v-model:value="m.to" size="small" aria-label="新路径前缀" placeholder="新路径前缀，如 /media" />
              <n-button
                size="tiny"
                secondary
                :aria-label="'为第 ' + (idx + 1) + ' 条路径映射选择新路径目录'"
                title="选择新路径目录"
                @click="openPicker('mapping', idx)"
              >
                选择
              </n-button>
              <n-button size="tiny" type="error" quaternary @click="removePathMapping(idx)">删</n-button>
            </div>
            <n-button size="tiny" dashed @click="addPathMapping">+ 添加路径映射</n-button>
          </div>
        </n-form-item>

        <n-form-item label="新导入用户的默认密码">
          <n-input
            v-model:value="migForm.default_password"
            type="password"
            show-password-on="click"
            aria-label="新导入用户的默认密码"
            placeholder="留空则默认使用 EmbyMigrate123!"
          />
        </n-form-item>

        <!-- Advanced Manual Overrides -->
        <div class="mb-3">
          <button
            type="button"
            class="text-xs text-[var(--accent)] font-medium hover:underline"
            @click="showAdvancedMig = !showAdvancedMig"
          >
            {{ showAdvancedMig ? '▾ 收起手动指定路径与高级选项' : '▸ 高级选项（手动指定 db / root 路径、覆盖策略）' }}
          </button>
          <div v-if="showAdvancedMig" class="mt-2 p-3 admin-well space-y-2">
            <n-form-item label="root/default 目录（可选覆盖）" :show-feedback="false">
              <div class="flex gap-2 w-full">
                <n-input v-model:value="migForm.root_default_dir" aria-label="root/default 目录" placeholder="例如：/emby-config/root/default" />
                <n-button size="small" secondary aria-label="选择 root/default 目录" @click="openPicker('root')">选择</n-button>
              </div>
            </n-form-item>
            <n-form-item label="users.db 文件路径（可选覆盖）" :show-feedback="false">
              <n-input v-model:value="migForm.users_db_path" aria-label="users.db 文件路径" placeholder="例如：/emby-config/data/users.db" />
            </n-form-item>
            <n-form-item label="library.db 文件路径（可选覆盖）" :show-feedback="false">
              <n-input v-model:value="migForm.library_db_path" aria-label="library.db 文件路径" placeholder="例如：/emby-config/data/library.db" />
            </n-form-item>
            <n-form-item label="旧库原始快照目录（可选，整库克隆时保存 library.db / users.db）" :show-feedback="false">
              <div class="flex gap-2 w-full">
                <n-input v-model:value="migForm.snapshot_dir" aria-label="旧库原始快照目录" placeholder="例如：/app/data/emby-snapshots，留空则不保存原始库" />
                <n-button size="small" secondary aria-label="选择旧库原始快照保存目录" @click="openPicker('snapshot')">选择</n-button>
              </div>
            </n-form-item>
            <n-checkbox v-model:checked="migForm.overwrite" class="pt-1">
              允许覆盖已有同路径条目 / 观看记录
            </n-checkbox>
          </div>
        </div>

        <div class="flex items-center gap-2">
          <n-button secondary :loading="migLoading" @click="previewMigration">1. 预检迁移内容</n-button>
          <n-button type="primary" :loading="migLoading" @click="runMigration">2. 确认执行迁移</n-button>
        </div>
        <div class="text-xs text-ink-muted pt-1">
          迁移在服务端后台任务中执行，提交后可以关闭页面；进度可在本页或「运维监控 → 后台任务」随时查看。
        </div>
      </n-form>

      <!-- Background migration task progress -->
      <div v-if="migTask" class="mt-4 p-3.5 admin-well text-xs text-ink-secondary space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <span class="font-semibold text-[var(--accent)]">迁移任务</span>
            <n-tag size="tiny" :type="migTaskTagType">{{ migTaskTagLabel }}</n-tag>
            <span class="text-xs text-ink-muted font-mono">{{ migTask.id.slice(0, 8) }}</span>
          </div>
          <div class="flex items-center gap-1.5">
            <n-button v-if="migTaskRunning" size="tiny" secondary @click="resumeMigrationTask(migTask.id)">
              重新载入进度
            </n-button>
            <n-button v-if="migTaskRunning" size="tiny" type="error" secondary @click="cancelMigrationTask">
              取消迁移
            </n-button>
          </div>
        </div>
        <n-progress
          v-if="migTask.total > 0"
          type="line"
          :percentage="migTaskPercent"
          :status="migTask.status === 'failed' ? 'error' : migTask.status === 'completed' ? 'success' : 'default'"
          :height="8"
        />
        <div class="text-xs">
          {{ migTask.message || '等待执行…' }}
          <span v-if="migTask.total > 0" class="text-ink-muted">（{{ migTask.progress }} / {{ migTask.total }}）</span>
        </div>
        <div v-if="migTask.error" class="text-[var(--text-secondary)] break-all">错误：{{ migTask.error }}</div>
        <div v-if="migTask.status === 'completed'" class="text-xs text-[var(--text-primary)]">
          迁移完成，可前往「运维监控 → 后台任务」查看完整记录。
        </div>
      </div>

      <!-- Preview Report -->
      <div
        v-if="migPreview"
        class="mt-4 p-3.5 admin-well text-xs text-ink-secondary space-y-2"
      >
        <div class="font-semibold text-[var(--accent)]">预检报告</div>
        <div v-if="migPreview.resolved" class="text-xs text-ink-muted space-y-0.5 font-mono break-all">
          <div v-if="migPreview.resolved.root_default_dir">root/default: {{ migPreview.resolved.root_default_dir }}</div>
          <div v-if="migPreview.resolved.library_db_path">library.db: {{ migPreview.resolved.library_db_path }}</div>
          <div v-if="migPreview.resolved.users_db_path">users.db: {{ migPreview.resolved.users_db_path }}</div>
        </div>

        <div class="grid grid-cols-2 gap-2 pt-1">
          <div class="admin-tile px-3 py-2">
            媒体库：<strong>{{ migPreview.libraries_found }}</strong>（新建 {{ migPreview.new_libraries_to_create }}）
          </div>
          <div class="admin-tile px-3 py-2">
            影视条目：<strong>{{ migPreview.items_found }}</strong>
            <span class="text-xs text-ink-muted ml-1">
              (电影 {{ migPreview.movies_found }} / 剧集 {{ migPreview.series_found }} / 季 {{ migPreview.seasons_found }} / 集 {{ migPreview.episodes_found }})
            </span>
          </div>
          <div class="admin-tile px-3 py-2">
            旧用户：<strong>{{ migPreview.users_found }}</strong>（新建 {{ migPreview.new_users_to_create }}）
          </div>
          <div class="admin-tile px-3 py-2">
            观看记录：<strong>{{ migPreview.watch_records_found }}</strong>（预计可关联 <strong>{{ migPreview.matched_watch_records }}</strong>）
          </div>
          <div class="admin-tile px-3 py-2 col-span-2">
            整库元数据：合集 <strong>{{ migPreview.box_sets_found || 0 }}</strong> / 标签 <strong>{{ migPreview.tags_found || 0 }}</strong> / 章节 <strong>{{ migPreview.chapters_found || 0 }}</strong> / 媒体流 <strong>{{ migPreview.streams_found || 0 }}</strong>
          </div>
        </div>

        <div v-if="migPreview.libraries && migPreview.libraries.length > 0" class="space-y-1 pt-1">
          <div class="text-xs text-ink-muted">识别到的媒体库（路径已应用前缀映射）：</div>
          <div class="max-h-36 overflow-y-auto overflow-x-hidden admin-list">
            <div
              v-for="lib in migPreview.libraries"
              :key="lib.name"
              class="admin-row"
            >
              <div class="min-w-0 flex-1 space-y-0.5">
                <div class="flex items-center justify-between gap-2">
                  <span class="font-semibold text-ink">{{ lib.name }}</span>
                  <div class="flex items-center gap-1.5">
                    <span class="text-xs px-1.5 py-0.5 rounded bg-[var(--surface-sunken)] text-ink-secondary">{{ lib.kind }}</span>
                    <span
                      class="text-xs px-1.5 py-0.5 rounded font-medium"
                      :class="lib.exists ? 'bg-[var(--surface-sunken)] text-[var(--text-secondary)]' : 'bg-[var(--accent-soft)] text-[var(--text-primary)]'"
                    >
                      {{ lib.exists ? '已存在（合并路径）' : '将新建' }}
                    </span>
                  </div>
                </div>
                <div class="text-xs font-mono text-ink-muted break-all">
                  {{ (lib.paths || []).join(' ; ') || '（无目录路径）' }}
                </div>
              </div>
            </div>
          </div>
        </div>

        <div v-if="migPreview.warnings && migPreview.warnings.length > 0" class="pt-1 space-y-0.5 text-[var(--text-secondary)]">
          <div class="font-medium">注意事项：</div>
          <div v-for="(w, i) in migPreview.warnings" :key="i">• {{ w }}</div>
        </div>
      </div>

    <DirectoryPicker
      v-model:show="pickerOpen"
      :title="pickerTitle"
      :selected-paths="pickerSelected"
      @select="onPickerSelect"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { NButton, NCheckbox, NForm, NFormItem, NInput, NProgress, NTag, useMessage } from 'naive-ui'
import { apiFetch } from '../../../api/client'
import DirectoryPicker from '../../DirectoryPicker.vue'

const message = useMessage()

const showAdvancedMig = ref(false)
const migForm = reactive({
  emby_config_dir: '',
  users_db_path: '',
  library_db_path: '',
  snapshot_dir: '',
  root_default_dir: '',
  default_password: '',
  import_libraries: true,
  import_items: true,
  import_users: true,
  import_watch: true,
  overwrite: false,
  path_mappings: [] as { from: string; to: string }[],
})
const migPreview = ref<any>(null)
const migLoading = ref(false)

const migTask = ref<any>(null)
const migTaskId = ref('')
let migPollTimer: ReturnType<typeof setInterval> | null = null
const MIG_TASK_STORAGE_KEY = 'emby-lite:migrate-task-id'

const migTaskRunning = computed(() => {
  const st = migTask.value?.status
  return st === 'pending' || st === 'running'
})
const migTaskPercent = computed(() => {
  const t = migTask.value
  if (!t || !t.total) return 0
  return Math.min(100, Math.round((t.progress / t.total) * 100))
})
const migTaskTagLabel = computed(() => {
  switch (migTask.value?.status) {
    case 'pending': return '排队中'
    case 'running': return '迁移中'
    case 'completed': return '已完成'
    case 'failed': return '失败'
    case 'cancelled': return '已取消'
    default: return '未知'
  }
})
const migTaskTagType = computed<'default' | 'info' | 'success' | 'warning' | 'error'>(() => {
  switch (migTask.value?.status) {
    case 'pending': return 'default'
    case 'running': return 'info'
    case 'completed': return 'success'
    case 'failed': return 'error'
    case 'cancelled': return 'warning'
    default: return 'default'
  }
})

const pickerOpen = ref(false)
const pickerTarget = ref<'config' | 'root' | 'mapping' | 'snapshot'>('config')
const pickerMappingIdx = ref(-1)

const pickerTitle = computed(() => {
  if (pickerTarget.value === 'config') return '选择原 Emby 配置根目录'
  if (pickerTarget.value === 'root') return '选择 Emby root/default 目录'
  if (pickerTarget.value === 'snapshot') return '选择旧库原始快照保存目录'
  return '选择映射后的本机目录'
})

const pickerSelected = computed(() => {
  if (pickerTarget.value === 'config' && migForm.emby_config_dir) return [migForm.emby_config_dir]
  if (pickerTarget.value === 'root' && migForm.root_default_dir) return [migForm.root_default_dir]
  if (pickerTarget.value === 'snapshot' && migForm.snapshot_dir) return [migForm.snapshot_dir]
  if (pickerTarget.value === 'mapping' && pickerMappingIdx.value >= 0) {
    const val = migForm.path_mappings[pickerMappingIdx.value]?.to
    return val ? [val] : []
  }
  return []
})

function openPicker(target: 'config' | 'root' | 'mapping' | 'snapshot', idx = -1) {
  pickerTarget.value = target
  pickerMappingIdx.value = idx
  pickerOpen.value = true
}

function onPickerSelect(path: string) {
  if (pickerTarget.value === 'config') {
    migForm.emby_config_dir = path
  } else if (pickerTarget.value === 'root') {
    migForm.root_default_dir = path
  } else if (pickerTarget.value === 'snapshot') {
    migForm.snapshot_dir = path
  } else if (pickerTarget.value === 'mapping' && pickerMappingIdx.value >= 0) {
    migForm.path_mappings[pickerMappingIdx.value].to = path
  }
  pickerOpen.value = false
}

function addPathMapping() {
  migForm.path_mappings.push({ from: '', to: '' })
}

function removePathMapping(idx: number) {
  migForm.path_mappings.splice(idx, 1)
}

function buildMigrationPayload() {
  return {
    emby_config_dir: migForm.emby_config_dir.trim(),
    users_db_path: migForm.users_db_path.trim(),
    library_db_path: migForm.library_db_path.trim(),
    snapshot_dir: migForm.snapshot_dir.trim(),
    root_default_dir: migForm.root_default_dir.trim(),
    default_password: migForm.default_password,
    import_libraries: migForm.import_libraries,
    import_items: migForm.import_items,
    import_users: migForm.import_users,
    import_watch: migForm.import_watch,
    overwrite: migForm.overwrite,
    path_mappings: migForm.path_mappings
      .map((m) => ({ from: m.from.trim(), to: m.to.trim() }))
      .filter((m) => m.from && m.to),
  }
}

async function previewMigration() {
  migLoading.value = true
  try {
    migPreview.value = await apiFetch('/api/admin/migration/emby/preview', {
      method: 'POST',
      body: JSON.stringify(buildMigrationPayload()),
    })
    message.success('预检完成')
  } catch (e: any) {
    message.error(e.message || '预检失败')
  } finally {
    migLoading.value = false
  }
}

async function runMigration() {
  migLoading.value = true
  try {
    const res = await apiFetch('/api/admin/migration/emby/import', {
      method: 'POST',
      body: JSON.stringify(buildMigrationPayload()),
    })
    migPreview.value = null
    await resumeMigrationTask(res.task_id)
    message.success(res.queued ? '迁移任务已提交后台执行' : '已有相同的迁移任务在执行中')
  } catch (e: any) {
    message.error(e.message || '迁移提交失败')
  } finally {
    migLoading.value = false
  }
}

async function fetchMigrationTask(taskId: string) {
  return await apiFetch(`/api/admin/tasks/${taskId}`)
}

function clearStoredMigrationTask() {
  migTaskId.value = ''
  try {
    localStorage.removeItem(MIG_TASK_STORAGE_KEY)
  } catch {
    // ignore
  }
}

function stopMigrationPolling() {
  if (migPollTimer) {
    clearInterval(migPollTimer)
    migPollTimer = null
  }
}

async function resumeMigrationTask(taskId: string) {
  migTaskId.value = taskId
  try {
    localStorage.setItem(MIG_TASK_STORAGE_KEY, taskId)
  } catch {
    // ignore
  }
  stopMigrationPolling()
  try {
    migTask.value = await fetchMigrationTask(taskId)
  } catch {
    migTask.value = null
    clearStoredMigrationTask()
    return
  }
  if (migTaskRunning.value) {
    migPollTimer = setInterval(pollMigrationTask, 2000)
  } else {
    await settleMigrationTask()
  }
}

async function pollMigrationTask() {
  if (!migTaskId.value) return
  try {
    migTask.value = await fetchMigrationTask(migTaskId.value)
  } catch {
    return
  }
  if (!migTaskRunning.value) {
    stopMigrationPolling()
    await settleMigrationTask()
  }
}

async function settleMigrationTask() {
  const t = migTask.value
  if (!t) return
  clearStoredMigrationTask()
  if (t.status === 'completed') {
    message.success(t.message || '迁移完成')
  } else if (t.status === 'failed') {
    message.error(`迁移失败：${t.error || t.message || '未知错误'}`)
  } else if (t.status === 'cancelled') {
    message.warning('迁移已取消')
  }
}

async function cancelMigrationTask() {
  if (!migTask.value?.id) return
  try {
    await apiFetch(`/api/admin/tasks/${migTask.value.id}/cancel`, { method: 'POST' })
    message.success('已请求取消迁移')
    stopMigrationPolling()
    await resumeMigrationTask(migTask.value.id)
  } catch (e: any) {
    message.error(e.message || '取消失败')
  }
}

async function load() {
  if (migTaskId.value) {
    await resumeMigrationTask(migTaskId.value)
  }
}

defineExpose({ load })

onMounted(async () => {
  const saved = (() => {
    try {
      return localStorage.getItem(MIG_TASK_STORAGE_KEY) || ''
    } catch {
      return ''
    }
  })()
  if (saved) await resumeMigrationTask(saved)
})

onBeforeUnmount(stopMigrationPolling)
</script>
