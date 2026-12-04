<template>
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex items-center gap-2.5 min-w-0">
      <h2 class="text-base sm:text-lg font-semibold text-ink tracking-tight truncate">{{ title }}</h2>
      <slot name="meta" />
    </div>
    <div class="flex items-center gap-2 shrink-0">
      <slot />
    </div>
  </div>
</template>

<script setup lang="ts">
defineProps<{ title: string }>()
</script>
