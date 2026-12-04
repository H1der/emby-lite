<template>
  <AdminWebhooksPanel ref="panelRef" :libraries="libraries" />
</template>

<script setup lang="ts">
import { ref } from 'vue'
import AdminWebhooksPanel from '../../AdminWebhooksPanel.vue'
import { useAdminData } from '../../../composables/useAdminData'

const { libraries } = useAdminData()

const panelRef = ref<InstanceType<typeof AdminWebhooksPanel> | null>(null)

function loadAll() {
  return panelRef.value?.loadAll()
}

defineExpose({ loadAll })
</script>
