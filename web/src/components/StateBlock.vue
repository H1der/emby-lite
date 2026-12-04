<template>
  <div
    class="flex flex-col items-center justify-center text-center gap-3 rounded-xl border border-[var(--border)] bg-[var(--surface)]"
    :class="compact ? 'py-8 px-4' : 'py-14 px-6'"
    role="status"
    :aria-live="kind === 'error' ? 'assertive' : 'polite'"
  >
    <component :is="icon" class="text-ink-muted" :class="compact ? 'w-6 h-6' : 'w-8 h-8'" aria-hidden="true" />
    <div class="space-y-1">
      <p class="text-sm font-medium text-ink">{{ title }}</p>
      <p v-if="description" class="text-xs text-ink-muted max-w-md leading-relaxed">{{ description }}</p>
    </div>
    <div v-if="$slots.default" class="flex flex-wrap items-center justify-center gap-2 pt-1">
      <slot />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import IconInbox from '~icons/lucide/inbox'
import IconAlertTriangle from '~icons/lucide/triangle-exclamation-point'
import IconSearchX from '~icons/lucide/search-x'

const props = withDefaults(
  defineProps<{
    title: string
    description?: string
    kind?: 'empty' | 'error' | 'no-result'
    compact?: boolean
  }>(),
  { kind: 'empty', compact: false },
)

const icon = computed(() =>
  props.kind === 'error' ? IconAlertTriangle : props.kind === 'no-result' ? IconSearchX : IconInbox,
)
</script>
