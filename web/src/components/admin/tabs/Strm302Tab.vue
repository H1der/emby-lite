<template>
  <AdminStrm302Panel ref="panelRef" />
</template>

<script setup lang="ts">
import { ref } from 'vue'
import AdminStrm302Panel from '../../AdminStrm302Panel.vue'

const panelRef = ref<InstanceType<typeof AdminStrm302Panel> | null>(null)

function loadConfig() {
  return panelRef.value?.loadConfig()
}

defineExpose({ loadConfig })
</script>
