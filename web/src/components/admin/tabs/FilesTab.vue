<template>
  <div class="space-y-6 mx-auto w-full max-w-5xl">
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
