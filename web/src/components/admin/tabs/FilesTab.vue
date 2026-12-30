<template>
  <div>
    <AdminFilesPanel ref="filesRef" />
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import AdminFilesPanel from '../../AdminFilesPanel.vue'
const filesRef = ref<InstanceType<typeof AdminFilesPanel> | null>(null)

async function load() {
  await filesRef.value?.load()
}

defineExpose({ load })
</script>
