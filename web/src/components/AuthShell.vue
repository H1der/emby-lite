<template>
  <div class="ambient-canvas min-h-screen flex items-center justify-center p-4 relative">
    <!-- Theme control: three-way, matching the shell -->
    <div class="fixed top-4 right-4">
      <n-dropdown trigger="click" :options="themeOptions" :value="themeStore.mode" placement="bottom-end" @select="themeStore.setMode">
        <button
          type="button"
          class="w-10 h-10 rounded-lg glass-pill flex items-center justify-center text-ink-secondary hover:text-[var(--accent)] transition"
          :aria-label="'主题：' + themeLabel"
          :title="'主题：' + themeLabel"
        >
          <IconSun v-if="themeStore.mode === 'light'" class="w-4 h-4" aria-hidden="true" />
          <IconMoon v-else-if="themeStore.mode === 'dark'" class="w-4 h-4" aria-hidden="true" />
          <IconMonitor v-else class="w-4 h-4" aria-hidden="true" />
        </button>
      </n-dropdown>
    </div>

    <main class="glass-strong w-full rounded-2xl p-6 sm:p-8 space-y-6" :class="widthClass">
      <header class="text-center space-y-2">
        <div
          class="w-14 h-14 mx-auto rounded-xl accent-gradient text-white text-2xl font-bold flex items-center justify-center"
          aria-hidden="true"
        >
          E
        </div>
        <slot name="header" />
      </header>
      <slot />
    </main>
  </div>
</template>

<script setup lang="ts">
import { computed, h } from 'vue'
import { NDropdown } from 'naive-ui'
import IconMonitor from '~icons/lucide/monitor'
import IconMoon from '~icons/lucide/moon'
import IconSun from '~icons/lucide/sun'
import { useThemeStore } from '../stores/theme'

withDefaults(defineProps<{ widthClass?: string }>(), { widthClass: 'max-w-sm' })

const themeStore = useThemeStore()

const themeLabel = computed(() =>
  themeStore.mode === 'auto' ? '跟随系统' : themeStore.mode === 'dark' ? '深色' : '浅色',
)
const themeOptions = computed(() => [
  { key: 'light', label: '浅色', icon: () => h(IconSun, { size: 16 }) },
  { key: 'dark', label: '深色', icon: () => h(IconMoon, { size: 16 }) },
  { key: 'auto', label: '跟随系统', icon: () => h(IconMonitor, { size: 16 }) },
])
</script>
