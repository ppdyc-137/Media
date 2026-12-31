<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from '@/api'
import { useRuntimeStore } from '@/stores/runtime'
import { formatUnixTime, formatRelativeTime, formatDurationSec } from '@/utils/format'
import type { MediaTask, SyncRun } from '@/types'

const runtime = useRuntimeStore()
const runs = ref<SyncRun[]>([])
const tasks = ref<MediaTask[]>([])
const logVisible = ref(false)
const activeRun = ref<SyncRun | null>(null)

const dash = computed(() => runtime.snapshot)
const failedCount = computed(() => tasks.value.filter((t) => t.status === 'failed').length)

let timer: ReturnType<typeof setInterval> | null = null

async function load() {
  const [, r, t] = await Promise.all([
    runtime.refresh(true),
    api.listSyncRuns(undefined, 30, true),
    api.listMediaTasks(60, true),
  ])
  runs.value = r || []
  tasks.value = t || []
}

async function syncAll() {
  const res = await api.startAllSyncPaths()
  ElMessage.success(`已启动 ${res.started_count} 项同步`)
  await load()
}

async function refreshEmby() {
  await api.triggerEmbyRefresh()
  ElMessage.success('已通知 Emby 刷新')
  await load()
}

async function scanMissing() {
  await api.triggerFullExtract()
  ElMessage.success('已开始扫描')
  await load()
}

async function retryFailed() {
  await api.retryFailedMediaTasks()
  await load()
}

async function clearRuns() {
  await api.clearSyncRuns()
  await load()
}

async function clearTasks() {
  await api.clearMediaTasks()
  await load()
}

async function openLog(row: SyncRun) {
  activeRun.value = await api.getSyncRun(row.id)
  logVisible.value = true
}

function runStatus(s: SyncRun['status']) {
  return (
    { completed: ['成功', 'is-success'], running: ['运行中', 'is-running'], cancelled: ['已取消', 'is-warning'], failed: ['失败', 'is-danger'] } as Record<string, string[]>
  )[s]
}

function taskStatus(s: MediaTask['status']) {
  return (
    { completed: ['完成', 'is-success'], running: ['处理中', 'is-running'], pending: ['等待', ''], failed: ['失败', 'is-danger'] } as Record<string, string[]>
  )[s]
}

function changes(r: SyncRun) {
  if (r.status === 'running') return '…'
  const parts: string[] = []
  if (r.added_count) parts.push(`+${r.added_count}`)
  if (r.updated_count) parts.push(`~${r.updated_count}`)
  if (r.deleted_count) parts.push(`-${r.deleted_count}`)
  return parts.length ? parts.join('  ') : '无变化'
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
  <div class="page">
    <div class="stats">
      <div class="stat">
        <div class="num">{{ (dash?.stats.strm_files_count ?? 0).toLocaleString() }}</div>
        <div class="label">STRM 文件</div>
      </div>
      <div class="stat">
        <div class="num">{{ dash?.stats.sync_paths_count ?? 0 }}</div>
        <div class="label">同步规则</div>
      </div>
      <div class="stat">
        <div class="num">{{ dash?.stats.completed_media_tasks ?? 0 }}</div>
        <div class="label">已提取</div>
      </div>
      <div class="stat">
        <div class="num">{{ dash?.stats.pending_media_tasks ?? 0 }}</div>
        <div class="label">待提取</div>
      </div>
    </div>

    <div class="actions">
      <el-button type="primary" @click="syncAll">全部同步</el-button>
      <el-button @click="refreshEmby">刷新 Emby</el-button>
      <el-button @click="scanMissing">扫描缺失</el-button>
    </div>

    <section class="ms-panel">
      <div class="ms-panel-header">
        <span class="ms-panel-title">同步记录</span>
        <el-button text size="small" @click="clearRuns">清空</el-button>
      </div>
      <el-table :data="runs" empty-text="暂无记录">
        <el-table-column label="规则" min-width="160">
          <template #default="{ row }">{{ row.sync_path_name }}</template>
        </el-table-column>
        <el-table-column label="状态" width="100">
          <template #default="{ row }">
            <span class="ms-badge" :class="runStatus(row.status)[1]">
              <span class="ms-badge-dot" />{{ runStatus(row.status)[0] }}
            </span>
          </template>
        </el-table-column>
        <el-table-column label="变更" width="140">
          <template #default="{ row }"><span class="mono">{{ changes(row) }}</span></template>
        </el-table-column>
        <el-table-column label="耗时" width="90">
          <template #default="{ row }">
            <span class="mono">{{ formatDurationSec(row.started_at, row.finished_at) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="时间" width="110">
          <template #default="{ row }">
            <el-tooltip :content="formatUnixTime(row.started_at)" placement="top">
              <span class="muted">{{ formatRelativeTime(row.started_at) }}</span>
            </el-tooltip>
          </template>
        </el-table-column>
        <el-table-column width="70" align="right">
          <template #default="{ row }">
            <el-button link size="small" @click="openLog(row)">日志</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <section class="ms-panel">
      <div class="ms-panel-header">
        <span class="ms-panel-title">媒体信息提取</span>
        <div>
          <el-button v-if="failedCount" text size="small" @click="retryFailed">重试失败 ({{ failedCount }})</el-button>
          <el-button text size="small" @click="clearTasks">清理</el-button>
        </div>
      </div>
      <el-table :data="tasks" empty-text="暂无记录">
        <el-table-column label="名称" min-width="220" show-overflow-tooltip>
          <template #default="{ row }">{{ row.item_name || row.emby_item_id }}</template>
        </el-table-column>
        <el-table-column label="状态" width="100">
          <template #default="{ row }">
            <span class="ms-badge" :class="taskStatus(row.status)[1]">
              <span class="ms-badge-dot" />{{ taskStatus(row.status)[0] }}
            </span>
          </template>
        </el-table-column>
        <el-table-column label="编码" min-width="200" show-overflow-tooltip>
          <template #default="{ row }">
            <span v-if="row.codec_info" class="mono">{{ row.codec_info }}</span>
            <span v-else-if="row.last_error" class="err">{{ row.last_error }}</span>
          </template>
        </el-table-column>
        <el-table-column label="时间" width="110" align="right">
          <template #default="{ row }">
            <span class="muted">{{ formatRelativeTime(row.finished_at || row.updated_at) }}</span>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <el-dialog v-model="logVisible" :title="activeRun?.sync_path_name" width="680px">
      <div v-if="activeRun?.error_message" class="err" style="margin-bottom: 8px">
        {{ activeRun.error_message }}
      </div>
      <pre class="log mono">{{ activeRun?.logs || '无日志' }}</pre>
    </el-dialog>
  </div>
</template>

<style scoped>
.page {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.stats {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 16px;
}

.stat {
  background: var(--ms-surface);
  border: 1px solid var(--ms-border);
  border-radius: 8px;
  padding: 16px 20px;
}

.num {
  font-size: 26px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.label {
  margin-top: 2px;
  font-size: 12.5px;
  color: var(--ms-text-muted);
}

.actions {
  display: flex;
  gap: 8px;
}

.err {
  color: var(--ms-danger);
  font-size: 12.5px;
}

.log {
  margin: 0;
  padding: 12px;
  background: var(--ms-surface-subtle);
  border-radius: 6px;
  font-size: 12px;
  line-height: 1.6;
  max-height: 420px;
  overflow: auto;
  white-space: pre-wrap;
}
</style>
