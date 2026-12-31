export interface AppOption {
  app_id: string
  app_name: string
}

export interface Account {
  id: number
  name: string
  app_id: string
  app_name: string
  user_id: string
  username: string
  token_expires_at: number
  status: 'unauthorized' | 'authorized' | 'expired'
  last_error: string
  has_token: boolean
  created_at: number
  updated_at: number
}

export interface UserProfile {
  user_id: string
  user_name: string
  used_bytes: number
  total_bytes: number
  used_format: string
  total_format: string
  vip_level: string
  vip_expire: number
}

export interface QRSession {
  uid: string
  time: number
  sign: string
  qrcode_content: string
  app_id: string
  app_name: string
  account_id: number
  expires_at: number
}

export interface Breadcrumb {
  cid: string
  name: string
}

export interface FolderEntry {
  file_id: string
  parent_id: string
  name: string
  is_dir: boolean
}

export interface FolderListResponse {
  cid: string
  full_path: string
  breadcrumbs: Breadcrumb[]
  folders: FolderEntry[]
}

export interface SyncPath {
  id: number
  name: string
  account_id: number
  remote_cid: string
  remote_path: string
  local_dir: string
  emby_library_id: string
  emby_library_name: string
  video_exts: string[]
  exclude_patterns: string[]
  min_size_mb: number
  clean_empty_dirs: boolean
  cron_expr: string
  cron_enabled: boolean
  last_sync_at: number
  is_running?: boolean
}

export interface SyncRun {
  id: number
  sync_path_id: number
  sync_path_name: string
  trigger: string
  status: 'running' | 'completed' | 'failed' | 'cancelled'
  scanned_count: number
  added_count: number
  updated_count: number
  deleted_count: number
  skipped_count: number
  error_message: string
  logs?: string
  started_at: number
  finished_at: number
}

export interface SystemSettings {
  id?: number
  strm_base_url: string
  global_cron: string
  link_cache_ttl_minutes: number
  check_link_head: boolean
  emby_enabled: boolean
  emby_url: string
  emby_api_key: string
  refresh_after_sync: boolean
  refresh_debounce_sec: number
  auto_extract_media_info: boolean
  poll_after_refresh: boolean
  poll_interval_sec: number
  poll_max_attempts: number
  webhook_secret: string
  proxy_302_enabled: boolean
  proxy_302_listen_addr: string
  local_media_prefixes: string[]
}

export interface Proxy302Status {
  running: boolean
  listen_addr: string
  upstream_url: string
  last_error: string
}

export interface EmbyRuntimeStatus {
  pending_refreshes: number
  active_polls: number
  scanning_full: boolean
  last_refresh_at: number
  last_refresh_target: string
  last_refresh_error: string
}

export interface EmbyServerInfo {
  id: string
  server_name: string
  version: string
}

export interface EmbyLibrary {
  id: string
  name: string
  collection_type: string
  locations: string[]
}

export interface MediaTask {
  id: number
  emby_item_id: string
  item_name: string
  item_type: string
  library_id: string
  source: 'poll' | 'webhook' | 'manual'
  status: 'pending' | 'running' | 'completed' | 'failed'
  codec_info: string
  attempts: number
  last_error: string
  created_at: number
  updated_at: number
  finished_at: number
}

export interface DashboardData {
  stats: {
    accounts_count: number
    authorized_accounts: number
    sync_paths_count: number
    strm_files_count: number
    pending_media_tasks: number
    completed_media_tasks: number
    failed_media_tasks: number
  }
  running_path_ids: number[]
  emby_enabled: boolean
  emby_url: string
  emby_runtime: EmbyRuntimeStatus
  proxy_302: Proxy302Status
  uptime_sec: number
  server_time: number
}
