import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '../stores/auth'
import { resolveLegacyAdminTab } from '../components/admin/adminMenu'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/setup',
      name: 'setup',
      component: () => import('../views/SetupView.vue'),
      meta: { public: true, title: '初始化' },
    },
    {
      path: '/login',
      name: 'login',
      component: () => import('../views/LoginView.vue'),
      meta: { public: true, title: '登录' },
    },
    {
      path: '/',
      component: () => import('../layouts/AppLayout.vue'),
      children: [
        { path: '', name: 'home', component: () => import('../views/HomeView.vue'), meta: { title: '首页' } },
        {
          path: 'library/:id',
          name: 'library',
          component: () => import('../views/LibraryView.vue'),
          meta: { title: '媒体库' },
        },
        {
          path: 'item/:id',
          name: 'item',
          component: () => import('../views/ItemDetailView.vue'),
          meta: { title: '详情' },
        },
        {
          path: 'play/:id',
          name: 'play',
          component: () => import('../views/PlayView.vue'),
          meta: { title: '播放' },
        },
        {
          path: 'admin',
          component: () => import('../views/AdminView.vue'),
          meta: { admin: true, title: '管理控制台' },
          children: [
            {
              path: '',
              name: 'admin',
              redirect: (to) => resolveLegacyAdminTab(to.query.tab),
            },
            {
              path: 'overview',
              name: 'admin-overview',
              component: () => import('../components/admin/tabs/DashboardTab.vue'),
              meta: { admin: true, adminGroup: 'overview', adminSection: 'overview', title: '概览 · 管理控制台' },
            },
            // 插件管理
            {
              path: 'plugins',
              name: 'admin-plugins',
              component: () => import('../components/admin/tabs/PluginManagementTab.vue'),
              meta: { admin: true, adminGroup: 'plugins', adminSection: 'plugins', title: '插件管理 · 管理控制台' },
            },
            {
              path: 'plugins/:id',
              name: 'admin-plugin-detail',
              component: () => import('../components/admin/tabs/PluginDetailTab.vue'),
              meta: { admin: true, adminGroup: 'plugins', adminSection: 'plugins', title: '插件配置 · 管理控制台' },
            },
            // 媒体管理
            {
              path: 'media/libraries',
              name: 'admin-media-libraries',
              component: () => import('../components/admin/tabs/LibrariesTab.vue'),
              meta: { admin: true, adminGroup: 'media', adminSection: 'media-libraries', title: '媒体库 · 管理控制台' },
            },
            {
              path: 'media/virtual',
              name: 'admin-media-virtual',
              component: () => import('../components/admin/tabs/VirtualLibrariesTab.vue'),
              meta: { admin: true, adminGroup: 'media', adminSection: 'media-virtual', title: '虚拟库 · 管理控制台' },
            },
            {
              path: 'media/metadata',
              name: 'admin-media-metadata',
              component: () => import('../components/admin/tabs/ScraperTab.vue'),
              meta: { admin: true, adminGroup: 'media', adminSection: 'media-metadata', title: '刮削与元数据 · 管理控制台' },
            },
            {
              path: 'media/files',
              name: 'admin-media-files',
              component: () => import('../components/admin/tabs/FilesTab.vue'),
              meta: { admin: true, adminGroup: 'media', adminSection: 'media-files', title: '文件管理 · 管理控制台' },
            },
            // 播放与体验
            {
              path: 'playback/strm302',
              name: 'admin-playback-strm302',
              redirect: { name: 'admin-plugin-detail', params: { id: 'strm302' } },
            },
            {
              path: 'playback/intro',
              name: 'admin-playback-intro',
              component: () => import('../components/admin/tabs/IntroMarkersTab.vue'),
              meta: { admin: true, adminGroup: 'playback', adminSection: 'playback-intro', title: '片头与片尾 · 管理控制台' },
            },
            {
              path: 'playback/display',
              name: 'admin-playback-display',
              component: () => import('../components/admin/tabs/DisplayEnhanceTab.vue'),
              meta: { admin: true, adminGroup: 'playback', adminSection: 'playback-display', title: '展示与搜索 · 管理控制台' },
            },
            {
              path: 'playback/danmaku',
              name: 'admin-playback-danmaku',
              redirect: { name: 'admin-plugin-detail', params: { id: 'danmaku' } },
            },
            // 用户与访问
            {
              path: 'access/users',
              name: 'admin-access-users',
              component: () => import('../components/admin/tabs/UsersTab.vue'),
              meta: { admin: true, adminGroup: 'access', adminSection: 'access-users', title: '用户管理 · 管理控制台' },
            },
            {
              path: 'access/groups',
              name: 'admin-access-groups',
              component: () => import('../components/admin/tabs/AccessGroupsTab.vue'),
              meta: { admin: true, adminGroup: 'access', adminSection: 'access-groups', title: '权限组 · 管理控制台' },
            },
            {
              path: 'access/sessions',
              name: 'admin-access-sessions',
              component: () => import('../components/admin/tabs/SessionsTab.vue'),
              meta: { admin: true, adminGroup: 'access', adminSection: 'access-sessions', title: '设备与会话 · 管理控制台' },
            },
            {
              path: 'access/api-keys',
              name: 'admin-access-api-keys',
              component: () => import('../components/admin/tabs/ApiKeysTab.vue'),
              meta: { admin: true, adminGroup: 'access', adminSection: 'access-api-keys', title: 'API 密钥 · 管理控制台' },
            },
            // 运维监控
            {
              path: 'ops/tasks',
              name: 'admin-ops-tasks',
              component: () => import('../components/admin/tabs/TasksTab.vue'),
              meta: { admin: true, adminGroup: 'ops', adminSection: 'ops-tasks', title: '后台任务 · 管理控制台' },
            },
            {
              path: 'ops/logs',
              name: 'admin-ops-logs',
              component: () => import('../components/admin/tabs/LogsAuditTab.vue'),
              meta: { admin: true, adminGroup: 'ops', adminSection: 'ops-logs', title: '日志与审计 · 管理控制台' },
            },
            {
              path: 'ops/backup',
              name: 'admin-ops-backup',
              component: () => import('../components/admin/tabs/BackupMaintenanceTab.vue'),
              meta: { admin: true, adminGroup: 'ops', adminSection: 'ops-backup', title: '备份与维护 · 管理控制台' },
            },
            {
              path: 'ops/migration',
              name: 'admin-ops-migration',
              component: () => import('../components/admin/tabs/MigrationTab.vue'),
              meta: { admin: true, adminGroup: 'ops', adminSection: 'ops-migration', title: '数据迁移 · 管理控制台' },
            },
            // 系统设置
            {
              path: 'settings/general',
              name: 'admin-settings-general',
              component: () => import('../components/admin/tabs/SettingsTab.vue'),
              meta: { admin: true, adminGroup: 'settings', adminSection: 'settings-general', title: '基础配置 · 管理控制台' },
            },
            {
              path: 'settings/network',
              name: 'admin-settings-network',
              component: () => import('../components/admin/tabs/NetworkProxyTab.vue'),
              meta: { admin: true, adminGroup: 'settings', adminSection: 'settings-network', title: '网络与发现 · 管理控制台' },
            },
            {
              path: 'settings/notifications',
              name: 'admin-settings-notifications',
              component: () => import('../components/admin/tabs/WebhooksTab.vue'),
              meta: { admin: true, adminGroup: 'settings', adminSection: 'settings-notifications', title: '通知与 Webhook · 管理控制台' },
            },
            {
              path: ':catchAll(.*)*',
              redirect: '/admin/overview',
            },
          ],
        },
      ],
    },
    // Unknown paths fall back to the home route instead of a blank screen.
    { path: '/:pathMatch(.*)*', redirect: { name: 'home' } },
  ],
  // Restore the previous scroll position on back/forward, otherwise start at top.
  scrollBehavior(to, from, savedPosition) {
    if (savedPosition) return savedPosition
    if (to.hash) return { el: to.hash, behavior: 'smooth' }
    return { top: 0 }
  },
})

router.beforeEach(async (to) => {
  const auth = useAuthStore()
  if (!auth.bootstrapped) await auth.bootstrap()
  if (!auth.initialized) {
    return to.name !== 'setup' ? { name: 'setup' } : true
  }
  if (to.name === 'setup') {
    return auth.isAuthenticated ? { name: 'home' } : { name: 'login' }
  }
  if (!to.meta.public && !auth.isAuthenticated) {
    return { name: 'login', query: { redirect: to.fullPath } }
  }
  if (to.meta.admin && !auth.isAdmin) return { name: 'home' }
  return true
})

router.afterEach((to) => {
  const title = (to.meta.title as string | undefined) || ''
  document.title = title ? `${title} · Emby-Lite` : 'Emby-Lite'
})

export default router
