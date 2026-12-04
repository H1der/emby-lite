<template>
  <AdminEnhancePanel ref="panelRef" />
</template>

<script setup lang="ts">
import { ref } from 'vue'
import AdminEnhancePanel from '../../AdminEnhancePanel.vue'

const panelRef = ref<InstanceType<typeof AdminEnhancePanel> | null>(null)

// The panel already loads itself on mount; AdminView only calls this for an
// explicit "刷新当前页" (force) request.
function load() {
  return panelRef.value?.load()
}

defineExpose({ load })
</script>
