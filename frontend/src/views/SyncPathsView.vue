<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api } from '@/api'
import { formatRelativeTime } from '@/utils/format'
import FolderPickerDialog from '@/components/FolderPickerDialog.vue'
import type { Account, EmbyLibrary, SyncPath } from '@/types'

const DEFAULT_EXTS = '.mp4, .mkv, .avi, .ts, .m2ts, .mov, .wmv, .flv, .iso, .webm, .rmvb'

const paths = ref<SyncPath[]>([])
const accounts = ref<Account[]>([])
const libraries = ref<EmbyLibrary[]>([])

const dialogVisible = ref(false)
const pickerVisible = ref(false)
const saving = ref(false)
const editingID = ref<number | null>(null)

const emptyForm = () => ({
  name: '',
  account_id: accounts.value[0]?.id || 0,
  remote_cid: '0',
  remote_path: '/',
  local_dir: '',
  emby_library_id: '',
  emby_library_name: '',
  video_exts_text: DEFAULT_EXTS,
  exclude_text: 'sample',
  min_size_mb: 10,
  clean_empty_dirs: true,
  cron_enabled: false,
  cron_expr: '',
})
const form = ref(emptyForm())

let timer: ReturnType<typeof setInterval> | null = null

async function load() {
  const [p, a] = await Promise.all([api.listSyncPaths(true), api.listAccounts()])
  paths.value = p || []
  accounts.value = a || []
  try {
    libraries.value = (await api.listEmbyLibraries(true)) || []
  } catch {
    libraries.value = []
  }
}

function openCreate() {
  editingID.value = null
  form.value = emptyForm()
  dialogVisible.value = true
}

function openEdit(row: SyncPath) {
  editingID.value = row.id
  form.value = {
    name: row.name,
    account_id: row.account_id,
    remote_cid: row.remote_cid,
    remote_path: row.remote_path,
    local_dir: row.local_dir,
    emby_library_id: row.emby_library_id || '',
    emby_library_name: row.emby_library_name || '',
    video_exts_text: (row.video_exts || []).join(', '),
    exclude_text: (row.exclude_patterns || []).join(', '),
    min_size_mb: row.min_size_mb,
    clean_empty_dirs: row.clean_empty_dirs,
    cron_enabled: row.cron_enabled,
    cron_expr: row.cron_expr || '',
  }
  dialogVisible.value = true
}

function onPicked(sel: { cid: string; path: string }) {
  form.value.remote_cid = sel.cid
  form.value.remote_path = sel.path
  if (!form.value.name.trim() && sel.path !== '/') {
    form.value.name = sel.path.split('/').filter(Boolean).pop() || ''
  }
}

function onLibraryChange(id: string) {
  form.value.emby_library_name = libraries.value.find((l) => l.id === id)?.name || ''
}

async function save() {
  const f = form.value
  const payload: Partial<SyncPath> = {
    name: f.name.trim(),
    account_id: f.account_id,
    remote_cid: f.remote_cid.trim() || '0',
    remote_path: f.remote_path.trim() || '/',
    local_dir: f.local_dir.trim(),
    emby_library_id: f.emby_library_id,
    emby_library_name: f.emby_library_name,
    video_exts: f.video_exts_text.split(/[,，\s]+/).filter(Boolean),
    exclude_patterns: f.exclude_text.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean),
    min_size_mb: f.min_size_mb,
    clean_empty_dirs: f.clean_empty_dirs,
    cron_enabled: f.cron_enabled,
    cron_expr: f.cron_expr.trim(),
  }
  saving.value = true
  try {
    if (editingID.value) await api.updateSyncPath(editingID.value, payload)
    else await api.createSyncPath(payload)
    dialogVisible.value = false
    await load()
  } finally {
    saving.value = false
  }
}

async function start(row: SyncPath) {
  await api.startSyncPath(row.id)
  ElMessage.success('已启动')
  await load()
}

async function stop(row: SyncPath) {
  await api.stopSyncPath(row.id)
  await load()
}

async function remove(row: SyncPath) {
  await ElMessageBox.confirm(`删除「${row.name}」？已生成的 STRM 文件会保留。`, '确认', { type: 'warning' })
  await api.deleteSyncPath(row.id)
  await load()
}

function accountName(id: number) {
  return accounts.value.find((a) => a.id === id)?.name || `#${id}`
}

onMounted(() => {
  load()
  timer = setInterval(() => {
    if (document.visibilityState === 'visible') load()
  }, 4000)
})

onBeforeUnmount(() => {
  if (timer) clearInterval(timer)
})
</script>

<template>
  <section class="ms-panel">
    <div class="ms-panel-header">
      <span class="ms-panel-title">同步规则</span>
      <el-button type="primary" size="small" @click="openCreate">添加</el-button>
    </div>

    <el-table :data="paths" empty-text="暂无规则">
      <el-table-column label="名称" width="150">
        <template #default="{ row }">
          <div>{{ row.name }}</div>
          <div class="muted small">{{ accountName(row.account_id) }}</div>
        </template>
      </el-table-column>
      <el-table-column label="115 目录" min-width="180" show-overflow-tooltip>
        <template #default="{ row }"><span class="mono">{{ row.remote_path }}</span></template>
      </el-table-column>
      <el-table-column label="本地目录" min-width="200" show-overflow-tooltip>
        <template #default="{ row }"><span class="mono">{{ row.local_dir }}</span></template>
      </el-table-column>
      <el-table-column label="Emby 库" width="120" show-overflow-tooltip>
        <template #default="{ row }">{{ row.emby_library_name || '全部' }}</template>
      </el-table-column>
      <el-table-column label="状态" width="130">
        <template #default="{ row }">
          <span v-if="row.is_running" class="ms-badge is-running"><span class="ms-badge-dot" />运行中</span>
          <span v-else class="muted">{{ formatRelativeTime(row.last_sync_at) }}</span>
        </template>
      </el-table-column>
      <el-table-column width="190" align="right">
        <template #default="{ row }">
          <el-button v-if="!row.is_running" link size="small" @click="start(row)">同步</el-button>
          <el-button v-else link size="small" @click="stop(row)">停止</el-button>
          <el-button link size="small" @click="openEdit(row)">编辑</el-button>
          <el-button link size="small" type="danger" @click="remove(row)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="dialogVisible" :title="editingID ? '编辑规则' : '添加规则'" width="600px">
      <el-form label-width="100px">
        <el-form-item label="名称">
          <el-input v-model="form.name" />
        </el-form-item>
        <el-form-item label="账号">
          <el-select v-model="form.account_id" style="width: 100%">
            <el-option v-for="a in accounts" :key="a.id" :label="a.name" :value="a.id" />
          </el-select>
        </el-form-item>
        <el-form-item label="115 目录">
          <div class="row">
            <el-input v-model="form.remote_path" @input="form.remote_cid = '0'" />
            <el-button @click="form.account_id ? (pickerVisible = true) : ElMessage.warning('请先选择账号')">浏览</el-button>
          </div>
        </el-form-item>
        <el-form-item label="本地目录">
          <el-input v-model="form.local_dir" placeholder="D:\strm\movies" />
        </el-form-item>
        <el-form-item label="Emby 库">
          <el-select v-model="form.emby_library_id" clearable placeholder="全部" style="width: 100%" @change="onLibraryChange">
            <el-option v-for="l in libraries" :key="l.id" :label="l.name" :value="l.id" />
          </el-select>
        </el-form-item>
        <el-form-item label="视频扩展名">
          <el-input v-model="form.video_exts_text" />
        </el-form-item>
        <el-form-item label="排除">
          <el-input v-model="form.exclude_text" placeholder="关键字或 re:正则，逗号分隔" />
        </el-form-item>
        <el-form-item label="最小体积 MB">
          <el-input-number v-model="form.min_size_mb" :min="0" />
        </el-form-item>
        <el-form-item label="清理空目录">
          <el-switch v-model="form.clean_empty_dirs" />
        </el-form-item>
        <el-form-item label="定时">
          <div class="row">
            <el-switch v-model="form.cron_enabled" />
            <el-input v-if="form.cron_enabled" v-model="form.cron_expr" placeholder="Cron，留空使用全局" />
          </div>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      </template>
    </el-dialog>

    <FolderPickerDialog v-model="pickerVisible" :account-id="form.account_id" @select="onPicked" />
  </section>
</template>

<style scoped>
.small {
  font-size: 12px;
}
.row {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
}
</style>
