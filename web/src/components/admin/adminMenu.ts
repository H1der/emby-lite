import type { Component } from 'vue'
import IconActivity from '~icons/lucide/activity'
import IconArrowRightLeft from '~icons/lucide/arrow-right-left'
import IconBell from '~icons/lucide/bell'
import IconCirclePlay from '~icons/lucide/circle-play'
import IconClapperboard from '~icons/lucide/clapperboard'
import IconDatabaseBackup from '~icons/lucide/database-backup'
import IconFolder from '~icons/lucide/folder'
import IconGlobe from '~icons/lucide/globe'
import IconKeyRound from '~icons/lucide/key-round'
import IconLayoutDashboard from '~icons/lucide/layout-dashboard'
import IconLibrary from '~icons/lucide/library'
import IconMessageSquareText from '~icons/lucide/message-square-text'
import IconMonitorSmartphone from '~icons/lucide/monitor-smartphone'
import IconPalette from '~icons/lucide/palette'
import IconRocket from '~icons/lucide/rocket'
import IconScrollText from '~icons/lucide/scroll-text'
import IconSearchCheck from '~icons/lucide/search-check'
import IconSettings from '~icons/lucide/settings'
import IconShield from '~icons/lucide/shield'
import IconSkipForward from '~icons/lucide/skip-forward'
import IconSlidersHorizontal from '~icons/lucide/sliders-horizontal'
import IconSparkles from '~icons/lucide/sparkles'
import IconUser from '~icons/lucide/user'
import IconUsers from '~icons/lucide/users'
import IconZap from '~icons/lucide/zap'

export type AdminGroupKey = 'overview' | 'media' | 'playback' | 'access' | 'ops' | 'settings'

export type AdminSectionKey =
  | 'overview'
  | 'media-libraries'
  | 'media-virtual'
  | 'media-metadata'
  | 'media-files'
  | 'playback-strm302'
  | 'playback-intro'
  | 'playback-display'
  | 'playback-danmaku'
  | 'access-users'
  | 'access-groups'
  | 'access-sessions'
  | 'access-api-keys'
  | 'ops-tasks'
  | 'ops-logs'
  | 'ops-backup'
  | 'ops-migration'
  | 'settings-general'
  | 'settings-network'
  | 'settings-notifications'

export type AdminBadgeKey = 'matchQueue' | 'runningTasks'

export interface AdminMenuItem {
  key: AdminSectionKey
  routeName: string
  path: string
  label: string
  description: string
  icon: Component
  badgeKey?: AdminBadgeKey
}

export interface AdminMenuGroup {
  key: AdminGroupKey
  label: string
  icon: Component
  /** Standalone first-level entry (no 2nd-level children). */
  direct?: AdminMenuItem
  children?: AdminMenuItem[]
}

/**
 * Frozen 6-domain admin taxonomy (see docs/adr/0001-frozen-admin-taxonomy.md).
 * New admin capabilities must be added as 2nd-level items under one of these 6 groups
 * or as sections inside an existing 2nd-level page; do not add a 7th top-level group.
 */
export const ADMIN_MENU_GROUPS: readonly AdminMenuGroup[] = [
  {
    key: 'overview',
    label: '概览',
    icon: IconLayoutDashboard,
    direct: {
      key: 'overview',
      routeName: 'admin-overview',
      path: '/admin/overview',
      label: '概览',
      description: '服务器运行状态、媒体库统计指标与热缓存监控',
      icon: IconLayoutDashboard,
    },
  },
  {
    key: 'media',
    label: '媒体管理',
    icon: IconClapperboard,
    children: [
      {
        key: 'media-libraries',
        routeName: 'admin-media-libraries',
        path: '/admin/media/libraries',
        label: '媒体库',
        description: '物理媒体库目录、实时监控、元数据获取源与排序管理',
        icon: IconLibrary,
      },
      {
        key: 'media-virtual',
        routeName: 'admin-media-virtual',
        path: '/admin/media/virtual',
        label: '虚拟库',
        description: '按类型、评分与年份动态聚合的虚拟逻辑视图库',
        icon: IconSparkles,
      },
      {
        key: 'media-metadata',
        routeName: 'admin-media-metadata',
        path: '/admin/media/metadata',
        label: '刮削与元数据',
        description: 'TMDB 刮削、待人工匹配队列、中文回退/豆瓣增强与 MediaInfo 持久化',
        icon: IconSearchCheck,
        badgeKey: 'matchQueue',
      },
      {
        key: 'media-files',
        routeName: 'admin-media-files',
        path: '/admin/media/files',
        label: '文件管理',
        description: '受限媒体目录文件管理与受控白名单深度删除策略',
        icon: IconFolder,
      },
    ],
  },
  {
    key: 'playback',
    label: '播放与体验',
    icon: IconCirclePlay,
    children: [
      {
        key: 'playback-strm302',
        routeName: 'admin-playback-strm302',
        path: '/admin/playback/strm302',
        label: 'STRM 302',
        description: 'STRM 302 直链解析管线、匹配规则与在线追踪测试',
        icon: IconRocket,
      },
      {
        key: 'playback-intro',
        routeName: 'admin-playback-intro',
        path: '/admin/playback/intro',
        label: '片头与片尾',
        description: '片头片尾跳过标记、在线片头库、音频指纹与快进行为打标',
        icon: IconSkipForward,
      },
      {
        key: 'playback-display',
        routeName: 'admin-playback-display',
        path: '/admin/playback/display',
        label: '展示与搜索',
        description: '播放源美化、详情展示增强、拼音排序、搜索范围与跨库虚拟多版本',
        icon: IconPalette,
      },
      {
        key: 'playback-danmaku',
        routeName: 'admin-playback-danmaku',
        path: '/admin/playback/danmaku',
        label: 'Web 弹幕',
        description: 'Web 播放器弹幕服务对接、简繁转换与缓存管理',
        icon: IconMessageSquareText,
      },
    ],
  },
  {
    key: 'access',
    label: '用户与访问',
    icon: IconUsers,
    children: [
      {
        key: 'access-users',
        routeName: 'admin-access-users',
        path: '/admin/access/users',
        label: '用户管理',
        description: '用户账号、主屏幕展示与库级可见权限管理',
        icon: IconUser,
      },
      {
        key: 'access-groups',
        routeName: 'admin-access-groups',
        path: '/admin/access/groups',
        label: '权限组',
        description: '播放/下载许可、隐藏库权限、设备上限与并发流模板',
        icon: IconShield,
      },
      {
        key: 'access-sessions',
        routeName: 'admin-access-sessions',
        path: '/admin/access/sessions',
        label: '设备与会话',
        description: '历史登录设备封禁管理与当前活跃播放会话监控',
        icon: IconMonitorSmartphone,
      },
      {
        key: 'access-api-keys',
        routeName: 'admin-access-api-keys',
        path: '/admin/access/api-keys',
        label: 'API 密钥',
        description: '供外部脚本与第三方工具调用标准接口的 API Key 生命周期管理',
        icon: IconKeyRound,
      },
    ],
  },
  {
    key: 'ops',
    label: '运维监控',
    icon: IconActivity,
    children: [
      {
        key: 'ops-tasks',
        routeName: 'admin-ops-tasks',
        path: '/admin/ops/tasks',
        label: '后台任务',
        description: 'SSE 实时任务队列进度监控与任务取消',
        icon: IconZap,
        badgeKey: 'runningTasks',
      },
      {
        key: 'ops-logs',
        routeName: 'admin-ops-logs',
        path: '/admin/ops/logs',
        label: '日志与审计',
        description: '系统内存环形运行日志与管理员操作审计日志',
        icon: IconScrollText,
      },
      {
        key: 'ops-backup',
        routeName: 'admin-ops-backup',
        path: '/admin/ops/backup',
        label: '备份与维护',
        description: '数据库备份、跨库可移植恢复与一键数据库维护',
        icon: IconDatabaseBackup,
      },
      {
        key: 'ops-migration',
        routeName: 'admin-ops-migration',
        path: '/admin/ops/migration',
        label: '数据迁移',
        description: '从旧 Emby 配置目录与数据库预检及整库迁移',
        icon: IconArrowRightLeft,
      },
    ],
  },
  {
    key: 'settings',
    label: '系统设置',
    icon: IconSettings,
    children: [
      {
        key: 'settings-general',
        routeName: 'admin-settings-general',
        path: '/admin/settings/general',
        label: '基础配置',
        description: '服务器显示名称、Emby 演员元数据目录与全局定时扫描计划',
        icon: IconSlidersHorizontal,
      },
      {
        key: 'settings-network',
        routeName: 'admin-settings-network',
        path: '/admin/settings/network',
        label: '网络与发现',
        description: '全局按域名分流出站代理与 UDP 7359 局域网发现配置',
        icon: IconGlobe,
      },
      {
        key: 'settings-notifications',
        routeName: 'admin-settings-notifications',
        path: '/admin/settings/notifications',
        label: '通知与 Webhook',
        description: '收藏剧集更新策略与 Emby / MoviePilot 兼容 Webhook 通知',
        icon: IconBell,
      },
    ],
  },
] as const

export const LEGACY_TAB_REDIRECTS: Record<string, string> = {
  dashboard: '/admin/overview',
  libraries: '/admin/media/libraries',
  virtual: '/admin/media/virtual',
  enhance: '/admin/playback/display',
  strm302: '/admin/playback/strm302',
  scraper: '/admin/media/metadata',
  tasks: '/admin/ops/tasks',
  users: '/admin/access/users',
  files: '/admin/media/files',
  webhooks: '/admin/settings/notifications',
  ops: '/admin/ops/backup',
  settings: '/admin/settings/general',
}

export function resolveLegacyAdminTab(tab?: unknown): string {
  if (typeof tab === 'string' && tab in LEGACY_TAB_REDIRECTS) {
    return LEGACY_TAB_REDIRECTS[tab]
  }
  return '/admin/overview'
}

export interface ResolvedAdminSection {
  group: AdminMenuGroup
  item: AdminMenuItem
  isDirect: boolean
}

const sectionIndex = new Map<AdminSectionKey, ResolvedAdminSection>()
for (const group of ADMIN_MENU_GROUPS) {
  if (group.direct) {
    sectionIndex.set(group.direct.key, { group, item: group.direct, isDirect: true })
  }
  if (group.children) {
    for (const item of group.children) {
      sectionIndex.set(item.key, { group, item, isDirect: false })
    }
  }
}

export function findAdminSection(sectionKey?: unknown): ResolvedAdminSection {
  if (typeof sectionKey === 'string' && sectionIndex.has(sectionKey as AdminSectionKey)) {
    return sectionIndex.get(sectionKey as AdminSectionKey)!
  }
  return sectionIndex.get('overview')!
}
