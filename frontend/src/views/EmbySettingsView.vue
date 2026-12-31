<script setup lang="ts">
import { ref, computed, onMounted } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from '@/api'
import { useRuntimeStore } from '@/stores/runtime'
import type { Proxy302Status, SystemSettings } from '@/types'

const runtime = useRuntimeStore()
const saving = ref(false)
const testing = ref(false)
const proxy = ref<Proxy302Status | null>(null)
const prefixes = ref('')

const form = ref<SystemSettings>({
  strm_base_url: '',
  global_cron: '',
  link_cache_ttl_minutes: 10,
  check_link_head: false,
  emby_enabled: false,
  emby_url: '',
  emby_api_key: '',
  refresh_after_sync: true,
  refresh_debounce_sec: 10,
  auto_extract_media_info: true,
  poll_after_refresh: true,
  poll_interval_sec: 15,
  poll_max_attempts: 12,
  webhook_secret: '',
  proxy_302_enabled: false,
  proxy_302_listen_addr: ':8095',
  local_media_prefixes: [],
})

const webhookURL = computed(() => {
  const base = (form.value.strm_base_url || window.location.origin).replace(/\/+$/, '')
  const s = form.value.webhook_secret?.trim()
  return s ? `${base}/emby/webhook?api_key=${encodeURIComponent(s)}` : `${base}/emby/webhook`
})

async function load() {
  const res = await api.getSettings()
  form.value = res.settings
  proxy.value = res.proxy_302
  prefixes.value = (res.settings.local_media_prefixes || []).join(', ')
}

async function test() {
  testing.value = true
  try {
    const res = await api.testEmby({
      emby_url: form.value.emby_url.trim(),
      emby_api_key: form.value.emby_api_key.trim(),
    })
    ElMessage.success(`${res.server.server_name} v${res.server.version}，${res.libraries.length} 个媒体库`)
  } finally {
    testing.value = false
  }
}

async function copyWebhook() {
  await navigator.clipboard.writeText(webhookURL.value)
  ElMessage.success('已复制')
}

async function save() {
  saving.value = true
  try {
    const res = await api.saveSettings({
      ...form.value,
      local_media_prefixes: prefixes.value.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean),
    })
    form.value = res.settings
    proxy.value = res.proxy_302
    runtime.refresh(true)
    ElMessage.success('已保存')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <el-form label-width="150px" class="form">
    <h3>STRM</h3>
    <el-form-item label="服务地址">
      <el-input v-model="form.strm_base_url" placeholder="http://192.168.1.10:12333" />
    </el-form-item>
    <el-form-item label="全局定时">
      <el-input v-model="form.global_cron" placeholder="Cron，留空关闭" />
    </el-form-item>
    <el-form-item label="直链缓存 (分钟)">
      <el-input-number v-model="form.link_cache_ttl_minutes" :min="1" :max="60" />
    </el-form-item>
    <el-form-item label="命中时 HEAD 校验">
      <el-switch v-model="form.check_link_head" />
    </el-form-item>

    <h3>Emby</h3>
    <el-form-item label="启用">
      <el-switch v-model="form.emby_enabled" />
    </el-form-item>
    <el-form-item label="地址">
      <el-input v-model="form.emby_url" placeholder="http://127.0.0.1:8096" />
    </el-form-item>
    <el-form-item label="API Key">
      <div class="row">
        <el-input v-model="form.emby_api_key" show-password />
        <el-button :loading="testing" @click="test">测试</el-button>
      </div>
    </el-form-item>
    <el-form-item label="同步后刷新">
      <el-switch v-model="form.refresh_after_sync" />
    </el-form-item>
    <el-form-item v-if="form.refresh_after_sync" label="防抖 (秒)">
      <el-input-number v-model="form.refresh_debounce_sec" :min="3" :max="300" />
    </el-form-item>
    <el-form-item label="自动提取媒体信息">
      <el-switch v-model="form.auto_extract_media_info" />
    </el-form-item>
    <el-form-item label="刷新后轮询">
      <el-switch v-model="form.poll_after_refresh" />
    </el-form-item>
    <el-form-item v-if="form.poll_after_refresh" label="轮询间隔 / 次数">
      <div class="row">
        <el-input-number v-model="form.poll_interval_sec" :min="5" :max="120" />
        <el-input-number v-model="form.poll_max_attempts" :min="2" :max="40" />
      </div>
    </el-form-item>
    <el-form-item label="Webhook 地址">
      <div class="row">
        <el-input :model-value="webhookURL" readonly />
        <el-button @click="copyWebhook">复制</el-button>
      </div>
    </el-form-item>
    <el-form-item label="Webhook 密钥">
      <el-input v-model="form.webhook_secret" />
    </el-form-item>

    <h3>
      302 代理
      <span class="ms-badge" :class="proxy?.running ? 'is-success' : proxy?.last_error ? 'is-danger' : ''">
        <span class="ms-badge-dot" />{{ proxy?.running ? proxy.listen_addr : proxy?.last_error || '未启动' }}
      </span>
    </h3>
    <el-form-item label="启用">
      <el-switch v-model="form.proxy_302_enabled" />
    </el-form-item>
    <el-form-item label="监听地址">
      <el-input v-model="form.proxy_302_listen_addr" placeholder=":8095" />
    </el-form-item>
    <el-form-item label="本地媒体前缀">
      <el-input v-model="prefixes" placeholder="/mnt/nas, D:\Media" />
    </el-form-item>

    <el-form-item>
      <el-button type="primary" :loading="saving" @click="save">保存</el-button>
    </el-form-item>
  </el-form>
</template>

<style scoped>
.form {
  max-width: 640px;
  background: var(--ms-surface);
  border: 1px solid var(--ms-border);
  border-radius: 8px;
  padding: 8px 28px 20px;
}

h3 {
  display: flex;
  align-items: center;
  gap: 12px;
  margin: 20px 0 14px;
  padding-bottom: 8px;
  border-bottom: 1px solid var(--ms-border);
  font-size: 14px;
  font-weight: 600;
}

.row {
  display: flex;
  gap: 8px;
  width: 100%;
}
</style>
