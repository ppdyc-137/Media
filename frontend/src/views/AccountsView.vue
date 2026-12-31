<script setup lang="ts">
import { ref, onMounted } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api } from '@/api'
import { formatRemainingTTL } from '@/utils/format'
import QrAuthDialog from '@/components/QrAuthDialog.vue'
import type { Account, AppOption } from '@/types'

const accounts = ref<Account[]>([])
const apps = ref<AppOption[]>([])

const createVisible = ref(false)
const createForm = ref({ name: '', app_id: '100195181' })

const qrVisible = ref(false)
const active = ref<Account | null>(null)

const tokenVisible = ref(false)
const tokenSaving = ref(false)
const tokenForm = ref({ app_id: '', access_token: '', refresh_token: '' })

async function load() {
  const [a, p] = await Promise.all([api.listAccounts(), api.list115Apps()])
  accounts.value = a || []
  apps.value = p || []
}

async function create() {
  if (!createForm.value.name.trim()) {
    ElMessage.warning('请输入名称')
    return
  }
  const acc = await api.createAccount({
    name: createForm.value.name.trim(),
    app_id: createForm.value.app_id,
  })
  createVisible.value = false
  createForm.value.name = ''
  await load()
  openQR(acc)
}

function openQR(acc: Account) {
  active.value = acc
  qrVisible.value = true
}

function openToken(acc: Account) {
  active.value = acc
  tokenForm.value = { app_id: acc.app_id, access_token: '', refresh_token: '' }
  tokenVisible.value = true
}

async function saveToken() {
  if (!active.value) return
  if (!tokenForm.value.access_token.trim() && !tokenForm.value.refresh_token.trim()) {
    ElMessage.warning('请填写令牌')
    return
  }
  tokenSaving.value = true
  try {
    await api.importAccountToken(active.value.id, {
      app_id: tokenForm.value.app_id.trim(),
      access_token: tokenForm.value.access_token.trim(),
      refresh_token: tokenForm.value.refresh_token.trim(),
    })
    ElMessage.success('已保存')
    tokenVisible.value = false
    await load()
  } finally {
    tokenSaving.value = false
  }
}

async function refresh(acc: Account) {
  await api.refreshAccountToken(acc.id)
  ElMessage.success('已续期')
  await load()
}

async function quota(acc: Account) {
  const p = await api.getAccountProfile(acc.id)
  await ElMessageBox.alert(
    `${p.user_name}　${p.used_format} / ${p.total_format}　${p.vip_level || ''}`,
    acc.name,
    { confirmButtonText: '关闭' },
  )
}

async function remove(acc: Account) {
  await ElMessageBox.confirm(`删除「${acc.name}」？`, '确认', { type: 'warning' })
  await api.deleteAccount(acc.id)
  await load()
}

onMounted(load)
</script>

<template>
  <section class="ms-panel">
    <div class="ms-panel-header">
      <span class="ms-panel-title">115 账号</span>
      <el-button type="primary" size="small" @click="createVisible = true">添加</el-button>
    </div>

    <el-table :data="accounts" empty-text="暂无账号">
      <el-table-column label="名称" min-width="140">
        <template #default="{ row }">
          <div>{{ row.name }}</div>
          <div v-if="row.last_error" class="err truncate" :title="row.last_error">{{ row.last_error }}</div>
        </template>
      </el-table-column>
      <el-table-column label="115 用户" min-width="150">
        <template #default="{ row }">
          <span v-if="row.user_id">{{ row.username }} <span class="muted mono">{{ row.user_id }}</span></span>
          <span v-else class="muted">—</span>
        </template>
      </el-table-column>
      <el-table-column label="状态" width="100">
        <template #default="{ row }">
          <span class="ms-badge" :class="row.status === 'authorized' ? 'is-success' : row.status === 'expired' ? 'is-danger' : ''">
            <span class="ms-badge-dot" />{{ row.status === 'authorized' ? '已授权' : row.status === 'expired' ? '已失效' : '未授权' }}
          </span>
        </template>
      </el-table-column>
      <el-table-column label="令牌" width="130">
        <template #default="{ row }">
          <span v-if="row.has_token && row.token_expires_at" class="muted">
            {{ formatRemainingTTL(row.token_expires_at).text }}
          </span>
          <span v-else class="muted">—</span>
        </template>
      </el-table-column>
      <el-table-column width="300" align="right">
        <template #default="{ row }">
          <el-button link size="small" @click="openQR(row)">扫码</el-button>
          <el-button link size="small" @click="openToken(row)">令牌</el-button>
          <el-button v-if="row.has_token" link size="small" @click="quota(row)">空间</el-button>
          <el-button v-if="row.has_token" link size="small" @click="refresh(row)">续期</el-button>
          <el-button link size="small" type="danger" @click="remove(row)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="createVisible" title="添加账号" width="400px">
      <el-form label-position="top">
        <el-form-item label="名称">
          <el-input v-model="createForm.name" />
        </el-form-item>
        <el-form-item label="AppID">
          <el-select v-model="createForm.app_id" style="width: 100%">
            <el-option v-for="a in apps" :key="a.app_id" :label="`${a.app_name} (${a.app_id})`" :value="a.app_id" />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="createVisible = false">取消</el-button>
        <el-button type="primary" @click="create">创建并扫码</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="tokenVisible" :title="`导入令牌 · ${active?.name || ''}`" width="460px">
      <el-form label-position="top">
        <el-form-item label="AppID">
          <el-input v-model="tokenForm.app_id" />
        </el-form-item>
        <el-form-item label="Refresh Token">
          <el-input v-model="tokenForm.refresh_token" type="textarea" :rows="3" />
        </el-form-item>
        <el-form-item label="Access Token">
          <el-input v-model="tokenForm.access_token" type="textarea" :rows="3" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="tokenVisible = false">取消</el-button>
        <el-button type="primary" :loading="tokenSaving" @click="saveToken">保存</el-button>
      </template>
    </el-dialog>

    <QrAuthDialog v-model="qrVisible" :account="active" :apps="apps" @authorized="load" />
  </section>
</template>

<style scoped>
.err {
  color: var(--ms-danger);
  font-size: 12px;
  max-width: 260px;
}
</style>
