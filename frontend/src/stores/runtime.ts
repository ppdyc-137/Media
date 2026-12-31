import { ref } from 'vue'
import { defineStore } from 'pinia'
import { api } from '@/api'
import type { DashboardData } from '@/types'

export const useRuntimeStore = defineStore('runtime', () => {
  const snapshot = ref<DashboardData | null>(null)
  const online = ref(true)
  const lastUpdatedAt = ref(0)

  async function refresh(silent = true) {
    try {
      const data = await api.getDashboard(silent)
      snapshot.value = data
      online.value = true
      lastUpdatedAt.value = Math.floor(Date.now() / 1000)
      return data
    } catch {
      online.value = false
      return null
    }
  }

  return {
    snapshot,
    online,
    lastUpdatedAt,
    refresh,
  }
})
