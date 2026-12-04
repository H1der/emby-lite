import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '../stores/auth'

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
          name: 'admin',
          component: () => import('../views/AdminView.vue'),
          meta: { admin: true, title: '管理控制台' },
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
