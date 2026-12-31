<script setup lang="ts">
import { onMounted, onBeforeUnmount } from 'vue'
import { useRoute } from 'vue-router'
import { useRuntimeStore } from '@/stores/runtime'

const route = useRoute()
const runtime = useRuntimeStore()

const tabs = [
  { path: '/', label: '概览' },
  { path: '/sync', label: '同步' },
  { path: '/accounts', label: '账号' },
  { path: '/emby', label: '设置' },
]

let timer: ReturnType<typeof setInterval> | null = null

onMounted(() => {
  runtime.refresh(true)
  timer = setInterval(() => {
    if (document.visibilityState === 'visible') runtime.refresh(true)
  }, 5000)
})

onBeforeUnmount(() => {
  if (timer) clearInterval(timer)
})
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="topbar-inner">
        <span class="brand">MediaSync</span>
        <nav class="tabs">
          <router-link
            v-for="t in tabs"
            :key="t.path"
            :to="t.path"
            class="tab"
            :class="{ active: route.path === t.path }"
          >
            {{ t.label }}
          </router-link>
        </nav>
        <div class="status">
          <span class="ms-badge" :class="runtime.online ? 'is-success' : 'is-danger'">
            <span class="ms-badge-dot" />服务
          </span>
          <span
            class="ms-badge"
            :class="
              !runtime.snapshot?.emby_enabled
                ? ''
                : runtime.snapshot?.emby_runtime.last_refresh_error
                  ? 'is-warning'
                  : 'is-success'
            "
          >
            <span class="ms-badge-dot" />Emby
          </span>
          <span
            class="ms-badge"
            :class="
              runtime.snapshot?.proxy_302.running
                ? 'is-success'
                : runtime.snapshot?.proxy_302.last_error
                  ? 'is-danger'
                  : ''
            "
          >
            <span class="ms-badge-dot" />302
          </span>
        </div>
      </div>
    </header>

    <main class="content">
      <router-view />
    </main>
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
}

.topbar {
  background: var(--ms-surface);
  border-bottom: 1px solid var(--ms-border);
  position: sticky;
  top: 0;
  z-index: 20;
}

.topbar-inner {
  max-width: 1200px;
  margin: 0 auto;
  height: 52px;
  padding: 0 24px;
  display: flex;
  align-items: center;
  gap: 32px;
}

.brand {
  font-weight: 700;
  font-size: 15px;
  letter-spacing: -0.01em;
}

.tabs {
  display: flex;
  gap: 4px;
  flex: 1;
}

.tab {
  padding: 6px 12px;
  border-radius: 6px;
  color: var(--ms-text-secondary);
  text-decoration: none;
  font-size: 13.5px;
}

.tab:hover {
  background: var(--ms-surface-subtle);
}

.tab.active {
  color: var(--ms-text);
  font-weight: 600;
  background: var(--ms-surface-subtle);
}

.status {
  display: flex;
  gap: 16px;
}

.content {
  max-width: 1200px;
  margin: 0 auto;
  padding: 24px;
}
</style>
