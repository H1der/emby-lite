/**
 * Shared admin-console state.
 *
 * AdminView used to own every ref for all twelve tabs inside one 1850-line
 * file. The store keeps that state in one place so the tab components stay
 * presentational, while the lazy-loading state machine (loadedTabs /
 * ensureTabLoaded) still lives in AdminView and keeps its exact behaviour:
 * every loader here is a plain async function, not a lifecycle hook, so
 * ensureTabLoaded can await it before the tab component is even mounted.
 *
 * One store instance is created per AdminView mount (provideAdminData) and
 * consumed by the tab subtree (useAdminData), so leaving /admin still discards
 * it exactly like the old component-local refs did.
 */
import {
  computed,
  inject,
  provide,
  reactive,
  ref,
  type ComputedRef,
  type InjectionKey,
  type Ref,
} from 'vue'
import { useMessage } from 'naive-ui'
import {
  apiFetch,
  getRecentRefreshConfig,
  getScraperEnhanceConfig,
} from '../api/client'
import { useAuthStore } from '../stores/auth'

export interface AdminSettingsForm {
  server_name: string
  emby_metadata_dir: string
  emby_metadata_writeback: boolean
  library_monitor_delay: number
  scheduled_refresh_hours: number
}

export interface AdminDataStore {
  dash: Ref<any>
  libraries: Ref<any[]>
  users: Ref<any[]>
  tasks: Ref<any[]>
  matchQueue: Ref<any[]>
  permissionGroups: Ref<any[]>
  libraryOptions: ComputedRef<{ label: string; value: string }[]>
  runningTaskCount: ComputedRef<number>
  settingsForm: AdminSettingsForm
  settingsStatus: { exists: boolean; writable: boolean }
  settingsMonitorStatus: Ref<any>
  settingsSchedulerStatus: Ref<any>
  showMetaDirPicker: Ref<boolean>
  sseConnected: Ref<boolean>
  tmdbStatus: Ref<any>
  tmdbForm: {
    api_key: string
    read_token: string
    api_base_url: string
    image_base_url: string
    proxy_url: string
    language: string
    auto_threshold: number
    write_nfo: boolean
  }
  scraperEnh: any
  recentRefresh: any
  loadDashboardTab(): Promise<void>
  loadLibrariesTab(): Promise<void>
  loadScraperTab(): Promise<void>
  loadTasks(): Promise<void>
  loadUsersTab(): Promise<void>
  loadSettingsTab(): Promise<void>
  selectMetaDir(path: string): void
  saveSettings(): Promise<void>
  formatBytes(bytes: number): string
  formatTime(iso?: string): string
  formatDuration(ms: number): string
  taskLibraryName(t: any): string
  taskDurationLabel(t: any): string
  formatTaskMessage(t: any): string
  taskTypeLabel(tp: string): string
  taskStatusType(status: string): 'default' | 'info' | 'success' | 'warning' | 'error'
  taskStatusLabel(status: string): string
}

export function createAdminData(): AdminDataStore {
  const message = useMessage()
  const auth = useAuthStore()

  const dash = ref<any>({})
  const libraries = ref<any[]>([])
  const users = ref<any[]>([])
  const tasks = ref<any[]>([])
  const matchQueue = ref<any[]>([])
  const permissionGroups = ref<any[]>([])
  // Owned by AdminView's SSE connection, read by the tasks tab status pill.
  const sseConnected = ref(false)

  const libraryOptions = computed(() => libraries.value.map((l) => ({ label: l.name, value: l.id })))
  const runningTaskCount = computed(
    () => tasks.value.filter((t) => t.status === 'running' || t.status === 'pending').length,
  )

  const settingsForm = reactive<AdminSettingsForm>({
    server_name: '',
    emby_metadata_dir: '',
    emby_metadata_writeback: true,
    library_monitor_delay: 60,
    scheduled_refresh_hours: 12,
  })
  const settingsStatus = reactive({ exists: false, writable: false })
  const settingsMonitorStatus = ref<any>(null)
  const settingsSchedulerStatus = ref<any>(null)
  const showMetaDirPicker = ref(false)

  const tmdbStatus = ref<any>({})
  const tmdbForm = reactive({
    api_key: '',
    read_token: '',
    api_base_url: 'https://api.themoviedb.org/3',
    image_base_url: 'https://image.tmdb.org/t/p',
    proxy_url: '',
    language: 'zh-CN',
    auto_threshold: 75,
    write_nfo: false,
  })
  const scraperEnh = reactive<any>({
    max_concurrent_count: 3,
    enable_alternative_title_fallback: true,
    fallback_languages: ['zh-SG', 'zh-HK', 'zh-TW'],
    block_non_fallback_language: false,
    enable_original_poster: false,
    enable_moviedb_episode_group: true,
    enable_missing_episodes_enhance: true,
    enable_local_episode_group: false,
    enable_douban_role: false,
  })
  const recentRefresh = reactive<any>({
    days: 3,
    mode: 'Fill',
    replace_existing_images: false,
    replace_existing_thumbnails: false,
    enable_premiere_date_filter: false,
    refresh_completed_series_episodes: false,
    library_ids: [] as string[],
  })

  function formatBytes(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
  }

  function formatTime(iso?: string): string {
    if (!iso) return ''
    const d = new Date(iso)
    if (Number.isNaN(d.getTime())) return iso
    const pad = (n: number) => String(n).padStart(2, '0')
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
  }

  function formatDuration(ms: number): string {
    if (!Number.isFinite(ms) || ms <= 0) return '0ms'
    if (ms < 1000) return `${Math.round(ms)}ms`
    if (ms < 10000) {
      const tenths = Math.round(ms / 100)
      return tenths % 10 === 0 ? `${tenths / 10}秒` : `${(tenths / 10).toFixed(1)}秒`
    }
    const totalSecs = Math.floor(ms / 1000)
    if (totalSecs < 60) return `${totalSecs}秒`
    const hours = Math.floor(totalSecs / 3600)
    const mins = Math.floor((totalSecs % 3600) / 60)
    const secs = totalSecs % 60
    if (hours === 0) {
      return secs === 0 ? `${mins}分` : `${mins}分${secs}秒`
    }
    if (mins === 0 && secs === 0) return `${hours}小时`
    if (secs === 0) return `${hours}小时${mins}分`
    return `${hours}小时${mins}分${secs}秒`
  }

  function taskLibraryName(t: any): string {
    if (t?.library_name) return String(t.library_name)
    let lid = t?.library_id ? String(t.library_id) : ''
    if (!lid && t?.payload_json) {
      try {
        const parsed = JSON.parse(t.payload_json)
        if (parsed?.library_id) lid = String(parsed.library_id)
      } catch {
        // ignore invalid payload json
      }
    }
    if (lid) {
      const matched = libraries.value.find((l) => l.id === lid)
      if (matched?.name) return matched.name
    }
    return ''
  }

  function taskDurationLabel(t: any): string {
    if (typeof t?.duration_ms === 'number' && t.duration_ms > 0) {
      return formatDuration(t.duration_ms)
    }
    if (t?.finished_at) {
      const startIso = t.started_at || t.created_at
      if (startIso) {
        const diff = new Date(t.finished_at).getTime() - new Date(startIso).getTime()
        if (diff >= 0) return formatDuration(diff)
      }
    }
    return ''
  }

  function formatTaskMessage(t: any): string {
    let msg = String(t?.message || '')
    const libName = taskLibraryName(t)
    if (libName && msg.startsWith(`【${libName}】`)) {
      msg = msg.slice(libName.length + 2)
    }
    // Format legacy historical scan completion messages like "完成 (4523000ms)：..."
    msg = msg.replace(/完成\s*\((\d+)ms\)/g, (_m, msStr) => `完成（耗时 ${formatDuration(Number(msStr))}）`)
    return msg
  }

  function taskTypeLabel(tp: string): string {
    if (tp === 'scan') return '媒体库扫描'
    if (tp === 'scan_paths') return '局部增量刷新'
    if (tp === 'probe') return '媒体信息探测'
    if (tp === 'extract_covers') return '提取影片封面'
    if (tp === 'scrape') return 'TMDB 刮削'
    if (tp === 'migrate_emby') return '从旧 Emby 迁移'
    if (tp === 'export_mediainfo') return '备份媒体信息'
    if (tp === 'restore_mediainfo') return '恢复媒体信息'
    if (tp === 'scan_intro') return '扫描片头片尾'
    if (tp === 'submit_intro_markers') return '共享片头片尾'
    if (tp === 'refresh_recent_metadata') return '刷新最近入库元数据'
    if (tp === 'maintain_database') return '一键数据库维护'
    return tp
  }

  function taskStatusType(status: string): 'default' | 'info' | 'success' | 'warning' | 'error' {
    switch (status) {
      case 'running': return 'info'
      case 'completed': return 'success'
      case 'failed': return 'error'
      case 'cancelled': return 'warning'
      default: return 'default'
    }
  }

  function taskStatusLabel(status: string): string {
    switch (status) {
      case 'pending': return '排队中'
      case 'running': return '执行中'
      case 'completed': return '已完成'
      case 'failed': return '失败'
      case 'cancelled': return '已取消'
      default: return status
    }
  }

  async function loadDashboardTab() {
    dash.value = await apiFetch('/api/admin/dashboard')
  }

  async function loadLibrariesTab() {
    const res = await apiFetch('/api/admin/libraries')
    libraries.value = res.items || []
  }

  async function loadScraperTab() {
    const [tmdb, q, enh, rr, libs] = await Promise.all([
      apiFetch('/api/admin/tmdb'),
      apiFetch('/api/admin/scraper/queue?status=pending'),
      getScraperEnhanceConfig().catch(() => null),
      getRecentRefreshConfig().catch(() => null),
      libraries.value.length ? Promise.resolve({ items: libraries.value }) : apiFetch('/api/admin/libraries'),
    ])
    tmdbStatus.value = tmdb
    tmdbForm.api_base_url = tmdb.api_base_url || 'https://api.themoviedb.org/3'
    tmdbForm.image_base_url = tmdb.image_base_url || 'https://image.tmdb.org/t/p'
    tmdbForm.language = tmdb.language || 'zh-CN'
    tmdbForm.auto_threshold = tmdb.auto_threshold || 75
    tmdbForm.write_nfo = Boolean(tmdb.write_nfo)
    matchQueue.value = q.items || []
    if (enh) {
      Object.assign(scraperEnh, enh)
      if (!Array.isArray(scraperEnh.fallback_languages)) scraperEnh.fallback_languages = ['zh-SG', 'zh-HK', 'zh-TW']
    }
    if (rr) {
      Object.assign(recentRefresh, rr)
      if (!Array.isArray(recentRefresh.library_ids)) recentRefresh.library_ids = []
    }
    if (libs?.items) libraries.value = libs.items
  }

  async function loadTasks() {
    const res = await apiFetch('/api/admin/tasks')
    tasks.value = res.items || []
  }

  async function loadUsersTab() {
    const [u, pg, l] = await Promise.all([
      apiFetch('/api/admin/users'),
      apiFetch('/api/admin/permission-groups'),
      libraries.value.length ? Promise.resolve({ items: libraries.value }) : apiFetch('/api/admin/libraries'),
    ])
    users.value = u.items || []
    permissionGroups.value = pg.items || []
    if (l.items) libraries.value = l.items
  }

  async function loadSettingsTab() {
    const s = await apiFetch('/api/admin/settings')
    settingsForm.server_name = s.server_name || ''
    settingsForm.emby_metadata_dir = s.emby_metadata_dir || ''
    settingsForm.emby_metadata_writeback = Boolean(s.emby_metadata_writeback)
    settingsForm.library_monitor_delay = Number(s.library_monitor_delay ?? 60)
    settingsForm.scheduled_refresh_hours = Number(s.scheduled_refresh_hours ?? 12)
    settingsStatus.exists = Boolean(s.emby_metadata_exists)
    settingsStatus.writable = Boolean(s.emby_metadata_writable)
    settingsMonitorStatus.value = s.monitor || null
    settingsSchedulerStatus.value = s.scheduler || null
  }

  function selectMetaDir(path: string) {
    settingsForm.emby_metadata_dir = path
    showMetaDirPicker.value = false
    message.success('已选择 Emby 元数据目录，请点击保存设置生效')
  }

  async function saveSettings() {
    await apiFetch('/api/admin/settings', {
      method: 'PUT',
      body: JSON.stringify({
        server_name: settingsForm.server_name,
        emby_metadata_dir: settingsForm.emby_metadata_dir,
        emby_metadata_writeback: settingsForm.emby_metadata_writeback,
        library_monitor_delay: settingsForm.library_monitor_delay,
        scheduled_refresh_hours: settingsForm.scheduled_refresh_hours,
      }),
    })
    auth.serverName = settingsForm.server_name
    message.success('设置已保存')
    await loadSettingsTab()
  }

  return {
    dash,
    libraries,
    users,
    tasks,
    matchQueue,
    permissionGroups,
    libraryOptions,
    runningTaskCount,
    settingsForm,
    settingsStatus,
    settingsMonitorStatus,
    settingsSchedulerStatus,
    showMetaDirPicker,
    sseConnected,
    tmdbStatus,
    tmdbForm,
    scraperEnh,
    recentRefresh,
    loadDashboardTab,
    loadLibrariesTab,
    loadScraperTab,
    loadTasks,
    loadUsersTab,
    loadSettingsTab,
    selectMetaDir,
    saveSettings,
    formatBytes,
    formatTime,
    formatDuration,
    taskLibraryName,
    taskDurationLabel,
    formatTaskMessage,
    taskTypeLabel,
    taskStatusType,
    taskStatusLabel,
  }
}

const ADMIN_DATA_KEY: InjectionKey<AdminDataStore> = Symbol('emby-lite-admin-data')

/** Called once by AdminView; every tab component below it injects the result. */
export function provideAdminData(): AdminDataStore {
  const store = createAdminData()
  provide(ADMIN_DATA_KEY, store)
  return store
}

export function useAdminData(): AdminDataStore {
  const store = inject(ADMIN_DATA_KEY, null)
  if (!store) throw new Error('useAdminData() must be used inside the AdminView subtree')
  return store
}