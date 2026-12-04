<template>
  <router-link
    :to="{ name: 'library', params: { id: lib.Id } }"
    class="group relative rounded-xl overflow-hidden aspect-[16/10] flex flex-col justify-end p-3 border border-[var(--border)] bg-[var(--surface-sunken)] transition hover:border-[var(--border-strong)] hover:shadow-[var(--shadow-card-hover)]"
    :aria-label="'打开媒体库 ' + lib.Name"
  >
    <img
      v-if="coverUrl"
      :src="coverUrl"
      :alt="lib.Name"
      loading="lazy"
      decoding="async"
      class="absolute inset-0 w-full h-full object-cover transition duration-300 group-hover:scale-[1.03]"
    />
    <span v-else class="absolute inset-0 accent-gradient opacity-90" aria-hidden="true"></span>
    <span class="absolute inset-0 bg-gradient-to-t from-black/70 via-black/20 to-transparent" aria-hidden="true"></span>
    <span class="relative z-10 text-sm font-semibold text-white truncate drop-shadow">{{ lib.Name }}</span>
  </router-link>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { itemImageUrl } from '../api/client'

const props = defineProps<{ lib: any }>()

const coverUrl = computed(() => {
  const tag = props.lib?.ImageTags?.Primary
  return tag ? itemImageUrl(props.lib.Id, 'Primary', tag, 640) : ''
})
</script>
