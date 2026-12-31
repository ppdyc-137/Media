<script setup lang="ts">
import { ref, watch, onBeforeUnmount } from 'vue'
import QRCode from 'qrcode'
import { ElMessage } from 'element-plus'
import { api } from '@/api'
import type { Account, AppOption } from '@/types'

const props = defineProps<{
  modelValue: boolean
  account: Account | null
  apps: AppOption[]
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', v: boolean): void
  (e: 'authorized'): void
}>()

const selectedAppID = ref('')
const customAppID = ref('')
const useCustom = ref(false)
const qrImageURL = ref('')
const qrStatus = ref<'idle' | 'loading' | 'waiting' | 'scanned' | 'expired'>('idle')
const statusTip = ref('')

let currentUID = ''
let pollTimer: ReturnType<typeof setTimeout> | null = null

function clearPoll() {
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
}

watch(
  () => props.modelValue,
  async (open) => {
    clearPoll()
    if (open && props.account) {
      const match = props.apps.some((a) => a.app_id === props.account?.app_id)
      if (match || !props.account.app_id) {
        useCustom.value = false
        selectedAppID.value = props.account.app_id || props.apps[0]?.app_id || '100195181'
      } else {
        useCustom.value = true
        customAppID.value = props.account.app_id
      }
      await loadQRCode()
    } else {
      currentUID = ''
      qrImageURL.value = ''
      qrStatus.value = 'idle'
    }
  },
)

async function loadQRCode() {
  if (!props.account) return
  clearPoll()
  const appId = useCustom.value ? customAppID.value.trim() : selectedAppID.value
  if (!appId) {
    ElMessage.warning('请先填写有效的 115 开放平台 AppID')
    return
  }
  qrStatus.value = 'loading'
  statusTip.value = '加载中'
  try {
    const session = await api.startQRCode(props.account.id, { app_id: appId })
    currentUID = session.uid
    qrImageURL.value = await QRCode.toDataURL(session.qrcode_content, {
      width: 216,
      margin: 1,
    })
    qrStatus.value = 'waiting'
    statusTip.value = '请用 115 App 扫码'
    schedulePoll(1500)
  } catch {
    qrStatus.value = 'expired'
    statusTip.value = '获取失败'
  }
}

function schedulePoll(delayMs: number) {
  clearPoll()
  pollTimer = setTimeout(pollOnce, delayMs)
}

async function pollOnce() {
  if (!props.modelValue || !props.account || !currentUID) return
  const pollingUID = currentUID
  try {
    const res = await api.pollQRCode(props.account.id, pollingUID)
    if (pollingUID !== currentUID || !props.modelValue) return

    if (res.status === 'waiting') {
      qrStatus.value = 'waiting'
      statusTip.value = '等待扫码'
      schedulePoll(1500)
    } else if (res.status === 'scanned') {
      qrStatus.value = 'scanned'
      statusTip.value = '已扫码，请在手机确认'
      schedulePoll(2500)
    } else if (res.status === 'confirmed') {
      clearPoll()
      ElMessage.success('授权成功')
      emit('authorized')
      emit('update:modelValue', false)
    } else {
      qrStatus.value = 'expired'
      statusTip.value = res.message || '二维码已过期'
    }
  } catch {
    qrStatus.value = 'expired'
    statusTip.value = '授权失败，请重试'
  }
}

onBeforeUnmount(clearPoll)
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    :title="`扫码授权 · ${account?.name || ''}`"
    width="440px"
    destroy-on-close
    @update:model-value="emit('update:modelValue', $event)"
  >
    <el-form label-position="top">
      <el-form-item label="AppID">
        <div style="display: flex; gap: 8px; width: 100%">
          <el-select
            v-if="!useCustom"
            v-model="selectedAppID"
            style="flex: 1"
            @change="loadQRCode"
          >
            <el-option
              v-for="item in apps"
              :key="item.app_id"
              :label="`${item.app_name} (${item.app_id})`"
              :value="item.app_id"
            />
          </el-select>
          <el-input
            v-else
            v-model="customAppID"
            class="mono"
            placeholder="输入自定义 115 开放平台 AppID"
            style="flex: 1"
          />
          <el-button @click="useCustom = !useCustom">
            {{ useCustom ? '内置列表' : '自定义' }}
          </el-button>
        </div>
      </el-form-item>
    </el-form>

    <div class="qr-box">
      <div v-if="qrImageURL && qrStatus !== 'loading'" class="qr-wrapper">
        <img :src="qrImageURL" alt="115 QR Code" class="qr-img" />
        <div v-if="qrStatus === 'expired'" class="qr-mask" @click="loadQRCode">
          <span>已过期，点击刷新</span>
        </div>
      </div>
      <div v-else class="qr-placeholder">加载中</div>

      <span
        class="ms-badge"
        :class="
          qrStatus === 'scanned'
            ? 'is-running'
            : qrStatus === 'expired'
              ? 'is-danger'
              : 'is-neutral'
        "
      >
        <span class="ms-badge-dot" />{{ statusTip }}
      </span>
      <el-button size="small" @click="loadQRCode">刷新</el-button>
    </div>
  </el-dialog>
</template>

<style scoped>
.qr-box {
  display: flex;
  flex-direction: column;
  align-items: center;
  padding: 8px 0 4px;
  gap: 14px;
}
.qr-wrapper {
  position: relative;
  width: 224px;
  height: 224px;
  border: 1px solid var(--ms-border);
  border-radius: 12px;
  overflow: hidden;
  display: flex;
  align-items: center;
  justify-content: center;
  background: #fff;
}
.qr-img {
  width: 212px;
  height: 212px;
}
.qr-mask {
  position: absolute;
  inset: 0;
  background: rgba(15, 23, 42, 0.8);
  color: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  font-size: 13px;
  font-weight: 500;
}
.qr-placeholder {
  width: 224px;
  height: 224px;
  border: 1px dashed var(--ms-border-strong);
  border-radius: 12px;
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--ms-text-muted);
  font-size: 12.5px;
}
</style>
