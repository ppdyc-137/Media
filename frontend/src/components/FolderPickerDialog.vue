<script setup lang="ts">
import { ref, watch } from 'vue'
import { Folder } from '@element-plus/icons-vue'
import { api } from '@/api'
import type { Breadcrumb, FolderEntry } from '@/types'

const props = defineProps<{
  modelValue: boolean
  accountId: number
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', v: boolean): void
  (e: 'select', payload: { cid: string; path: string }): void
}>()

const loading = ref(false)
const currentCID = ref('0')
const currentPath = ref('/')
const breadcrumbs = ref<Breadcrumb[]>([])
const folders = ref<FolderEntry[]>([])

watch(
  () => props.modelValue,
  async (open) => {
    if (open && props.accountId) {
      await navigateTo('0')
    }
  },
)

async function navigateTo(cid: string) {
  if (!props.accountId) return
  loading.value = true
  try {
    const res = await api.list115Folders(props.accountId, cid)
    currentCID.value = res.cid
    currentPath.value = res.full_path || '/'
    breadcrumbs.value = res.breadcrumbs?.length ? res.breadcrumbs : [{ cid: '0', name: '根目录' }]
    folders.value = res.folders || []
  } finally {
    loading.value = false
  }
}

function confirmCurrent() {
  emit('select', { cid: currentCID.value, path: currentPath.value })
  emit('update:modelValue', false)
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    title="选择目录"
    width="580px"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="crumb-bar">
      <el-breadcrumb separator="/">
        <el-breadcrumb-item v-for="item in breadcrumbs" :key="item.cid">
          <a class="crumb-link" @click.prevent="navigateTo(item.cid)">{{ item.name || '根目录' }}</a>
        </el-breadcrumb-item>
      </el-breadcrumb>
    </div>

    <div v-loading="loading" class="folder-list">
      <el-empty
        v-if="!loading && folders.length === 0"
        description="无子目录"
        :image-size="56"
      />
      <div
        v-for="dir in folders"
        :key="dir.file_id"
        class="folder-row"
        @click="navigateTo(dir.file_id)"
      >
        <el-icon class="folder-icon"><Folder /></el-icon>
        <span class="folder-name">{{ dir.name }}</span>
        <span class="folder-cid mono">CID {{ dir.file_id }}</span>
      </div>
    </div>

    <template #footer>
      <div class="picker-footer">
        <span class="selected-hint mono" :title="currentPath">
          {{ currentPath }}
        </span>
        <div>
          <el-button @click="emit('update:modelValue', false)">取消</el-button>
          <el-button type="primary" @click="confirmCurrent">选择</el-button>
        </div>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.crumb-bar {
  padding: 9px 12px;
  background: #f8fafc;
  border: 1px solid var(--ms-border);
  border-radius: 8px;
  margin-bottom: 12px;
}
.crumb-link {
  cursor: pointer;
  color: var(--ms-accent);
  font-weight: 500;
}
.folder-list {
  height: 320px;
  overflow-y: auto;
  border: 1px solid var(--ms-border);
  border-radius: 8px;
}
.folder-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid #f1f5f9;
  cursor: pointer;
  transition: background-color 0.12s;
}
.folder-row:hover {
  background-color: #f8fafc;
}
.folder-icon {
  color: #f59e0b;
  font-size: 17px;
}
.folder-name {
  flex: 1;
  font-size: 13.5px;
  color: var(--ms-text);
}
.folder-cid {
  font-size: 11.5px;
  color: var(--ms-text-muted);
}
.picker-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}
.selected-hint {
  font-size: 12px;
  color: var(--ms-text-secondary);
  max-width: 340px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
