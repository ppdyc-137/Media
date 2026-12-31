import axios from 'axios'
import { ElMessage } from 'element-plus'
import type {
  Account,
  AppOption,
  DashboardData,
  EmbyLibrary,
  EmbyRuntimeStatus,
  EmbyServerInfo,
  FolderListResponse,
  MediaTask,
  Proxy302Status,
  QRSession,
  SyncPath,
  SyncRun,
  SystemSettings,
  UserProfile,
} from '@/types'

interface ApiEnvelope<T> {
  code: number
  message: string
  data: T
  warning?: string
}

const http = axios.create({
  baseURL: '/api',
  timeout: 30000,
})

async function request<T>(promise: Promise<{ data: ApiEnvelope<T> }>, silentError = false): Promise<T> {
  try {
    const res = await promise
    if (res.data.warning) {
      ElMessage.warning(res.data.warning)
    }
    return res.data.data
  } catch (err: unknown) {
    let msg = '网络请求异常'
    if (axios.isAxiosError(err)) {
      msg = err.response?.data?.message || err.message || msg
    } else if (err instanceof Error) {
      msg = err.message
    }
    if (!silentError) {
      ElMessage.error(msg)
    }
    throw new Error(msg)
  }
}

export const api = {
  // 概览与系统配置
  getDashboard: (silent = false) => request<DashboardData>(http.get('/dashboard'), silent),
  getSettings: () =>
    request<{ settings: SystemSettings; proxy_302: Proxy302Status; emby_runtime: EmbyRuntimeStatus }>(
      http.get('/settings'),
    ),
  saveSettings: (payload: SystemSettings) =>
    request<{ settings: SystemSettings; proxy_302: Proxy302Status; emby_runtime: EmbyRuntimeStatus }>(
      http.put('/settings', payload),
    ),

  // 115 存储凭据管理
  list115Apps: () => request<AppOption[]>(http.get('/v115/apps')),
  listAccounts: () => request<Account[]>(http.get('/accounts')),
  createAccount: (payload: { name: string; app_id: string; app_name?: string }) =>
    request<Account>(http.post('/accounts', payload)),
  updateAccount: (id: number, payload: { name: string; app_id: string; app_name?: string }) =>
    request<Account>(http.put(`/accounts/${id}`, payload)),
  deleteAccount: (id: number) => request<{ deleted: number }>(http.delete(`/accounts/${id}`)),
  getAccountProfile: (id: number) => request<UserProfile>(http.get(`/accounts/${id}/profile`)),
  importAccountToken: (
    id: number,
    payload: { app_id?: string; app_name?: string; access_token: string; refresh_token: string },
  ) => request<Account>(http.post(`/accounts/${id}/token`, payload)),
  refreshAccountToken: (id: number) => request<Account>(http.post(`/accounts/${id}/refresh`)),
  startQRCode: (id: number, payload: { app_id: string; app_name?: string }) =>
    request<QRSession>(http.post(`/accounts/${id}/qrcode/start`, payload)),
  pollQRCode: (id: number, uid: string) =>
    request<{ status: 'waiting' | 'scanned' | 'confirmed' | 'expired'; message?: string; account?: Account }>(
      http.get(`/accounts/${id}/qrcode/poll`, { params: { uid } }),
      true,
    ),
  list115Folders: (accountId: number, cid = '0') =>
    request<FolderListResponse>(http.get(`/accounts/${accountId}/folders`, { params: { cid } })),

  // STRM 同步规则与运行记录
  listSyncPaths: (silent = false) => request<SyncPath[]>(http.get('/sync/paths'), silent),
  createSyncPath: (payload: Partial<SyncPath>) => request<SyncPath>(http.post('/sync/paths', payload)),
  updateSyncPath: (id: number, payload: Partial<SyncPath>) =>
    request<SyncPath>(http.put(`/sync/paths/${id}`, payload)),
  deleteSyncPath: (id: number) => request<{ deleted: number }>(http.delete(`/sync/paths/${id}`)),
  startSyncPath: (id: number) => request<{ started: number }>(http.post(`/sync/paths/${id}/start`)),
  stopSyncPath: (id: number) => request<{ stopped: boolean }>(http.post(`/sync/paths/${id}/stop`)),
  startAllSyncPaths: () => request<{ started_count: number }>(http.post('/sync/start-all')),
  listSyncRuns: (syncPathId?: number, limit = 30, silent = false) =>
    request<SyncRun[]>(http.get('/sync/runs', { params: { sync_path_id: syncPathId, limit } }), silent),
  getSyncRun: (id: number) => request<SyncRun>(http.get(`/sync/runs/${id}`)),
  clearSyncRuns: () => request<{ cleared: boolean }>(http.delete('/sync/runs')),

  // Emby 联动与媒体流探测
  testEmby: (payload: { emby_url: string; emby_api_key: string }) =>
    request<{ server: EmbyServerInfo; libraries: EmbyLibrary[] }>(http.post('/emby/test', payload)),
  listEmbyLibraries: (silent = false) => request<EmbyLibrary[]>(http.get('/emby/libraries'), silent),
  triggerEmbyRefresh: (payload?: { library_id?: string; library_name?: string }) =>
    request<{ submitted: boolean }>(http.post('/emby/refresh', payload || {})),
  triggerFullExtract: () => request<{ submitted: boolean }>(http.post('/emby/extract-all')),
  listMediaTasks: (limit = 60, silent = false) =>
    request<MediaTask[]>(http.get('/emby/tasks', { params: { limit } }), silent),
  retryFailedMediaTasks: () => request<{ retried_count: number }>(http.post('/emby/tasks/retry')),
  clearMediaTasks: () => request<{ cleared: boolean }>(http.delete('/emby/tasks')),
}
