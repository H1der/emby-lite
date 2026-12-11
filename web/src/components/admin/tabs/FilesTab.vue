<template>
  <div class="space-y-6 mx-auto w-full max-w-5xl">
    <AdminFilesPanel ref="filesRef" />
    <AdminDeepDeleteCard ref="deepDeleteRef" />
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import AdminFilesPanel from '../../AdminFilesPanel.vue'
import AdminDeepDeleteCard from './AdminDeepDeleteCard.vue'

const filesRef = ref<InstanceType<typeof AdminFilesPanel> | null>(null)
const deepDeleteRef = ref<InstanceType<typeof AdminDeepDeleteCard> | null>(null)

async function load() {
  await Promise.all([filesRef.value?.load(), deepDeleteRef.value?.load()])
}

defineExpose({ load })
</script>
