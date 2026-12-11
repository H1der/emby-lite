import { defineStore } from 'pinia'
import { ref } from 'vue'
import type { AdminBadgeKey } from '../components/admin/adminMenu'

/**
 * Lightweight shared UI state bridging AdminView (data/SSE owner) and
 * AppLayout (sidebar navigation owner) so live badges stay accurate across
 * 2nd-level items and roll up cleanly onto collapsed / rail 1st-level icons.
 */
export const useAdminUiStore = defineStore('adminUi', () => {
  const matchQueueCount = ref(0)
  const runningTaskCount = ref(0)

  function setMatchQueueCount(count: number) {
    matchQueueCount.value = Math.max(0, count)
  }

  function setRunningTaskCount(count: number) {
    runningTaskCount.value = Math.max(0, count)
  }

  function getBadgeCount(key?: AdminBadgeKey): number {
    if (key === 'matchQueue') return matchQueueCount.value
    if (key === 'runningTasks') return runningTaskCount.value
    return 0
  }

  function reset() {
    matchQueueCount.value = 0
    runningTaskCount.value = 0
  }

  return {
    matchQueueCount,
    runningTaskCount,
    setMatchQueueCount,
    setRunningTaskCount,
    getBadgeCount,
    reset,
  }
})
