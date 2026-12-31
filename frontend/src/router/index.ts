import { createRouter, createWebHistory } from 'vue-router'
import DashboardView from '@/views/DashboardView.vue'
import AccountsView from '@/views/AccountsView.vue'
import SyncPathsView from '@/views/SyncPathsView.vue'
import EmbySettingsView from '@/views/EmbySettingsView.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', name: 'dashboard', component: DashboardView, meta: { title: '概览' } },
    { path: '/sync', name: 'sync', component: SyncPathsView, meta: { title: '同步' } },
    { path: '/accounts', name: 'accounts', component: AccountsView, meta: { title: '账号' } },
    { path: '/emby', name: 'emby', component: EmbySettingsView, meta: { title: '设置' } },
  ],
})

export default router
