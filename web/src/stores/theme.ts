import { defineStore } from 'pinia'
import { computed, ref, watch } from 'vue'
import { darkTheme, type GlobalThemeOverrides } from 'naive-ui'

const THEME_KEY = 'emby_lite_theme'
const SIDEBAR_KEY = 'emby_lite_sidebar_collapsed'

export type ThemeMode = 'light' | 'dark' | 'auto'

/** Resolve the effective light/dark value, honouring the OS preference in auto mode. */
function prefersDark(): boolean {
  if (typeof window === 'undefined' || !window.matchMedia) return false
  return window.matchMedia('(prefers-color-scheme: dark)').matches
}

function readMode(): ThemeMode {
  const saved = localStorage.getItem(THEME_KEY)
  if (saved === 'light' || saved === 'dark' || saved === 'auto') return saved
  // Default to auto (follow the operating system).
  return 'auto'
}

/** Apply the html.dark class that Tailwind + the CSS variables key off. */
export function applyThemeClass(mode: ThemeMode) {
  const root = document.documentElement
  const dark = mode === 'dark' || (mode === 'auto' && prefersDark())
  root.classList.toggle('dark', dark)
  root.style.colorScheme = dark ? 'dark' : 'light'
}

export const useThemeStore = defineStore('theme', () => {
  const mode = ref<ThemeMode>(readMode())
  const systemDark = ref(prefersDark())
  const sidebarCollapsed = ref<boolean>(localStorage.getItem(SIDEBAR_KEY) === 'true')

  const isDark = computed(() => (mode.value === 'auto' ? systemDark.value : mode.value === 'dark'))

  function setMode(next: ThemeMode) {
    mode.value = next
    localStorage.setItem(THEME_KEY, next)
    applyThemeClass(next)
  }

  function toggleMode() {
    // Kept for the compact single-button affordance: flips between explicit
    // light and dark. The full three-way choice lives in the dropdown.
    setMode(isDark.value ? 'light' : 'dark')
  }

  function toggleSidebar() {
    sidebarCollapsed.value = !sidebarCollapsed.value
    localStorage.setItem(SIDEBAR_KEY, String(sidebarCollapsed.value))
  }

  const naiveTheme = computed(() => (isDark.value ? darkTheme : null))

  // Brand palette — deliberately NOT Naive's default green so the product keeps
  // its identity. Everything else is derived by Naive from these four values.
  const brand = {
    light: { primary: '#0284c7', hover: '#0ea5e9', pressed: '#0369a1' },
    dark: { primary: '#38bdf8', hover: '#7dd3fc', pressed: '#0284c7' },
  }

  const naiveThemeOverrides = computed<GlobalThemeOverrides>(() => {
    const b = isDark.value ? brand.dark : brand.light
    const common = {
      primaryColor: b.primary,
      primaryColorHover: b.hover,
      primaryColorPressed: b.pressed,
      primaryColorSuppl: b.hover,
      borderRadius: '10px',
      borderRadiusSmall: '8px',
      ...(isDark.value
        ? {
            infoColor: '#818cf8',
            successColor: '#34d399',
            warningColor: '#fbbf24',
            errorColor: '#fb7185',
          }
        : {
            infoColor: '#4f46e5',
            successColor: '#059669',
            warningColor: '#d97706',
            errorColor: '#e11d48',
          }),
    }
    return {
      common,
      Card: { borderRadius: '12px' },
      Button: {
        borderRadiusMedium: '10px',
        borderRadiusSmall: '8px',
        borderRadiusTiny: '6px',
      },
      Tag: { borderRadius: '6px' },
      Input: { borderRadius: '8px' },
      Select: { peers: { InternalSelection: { borderRadius: '8px' } } },
      Modal: { borderRadius: '14px' },
      Dialog: { borderRadius: '14px' },
      Popover: { borderRadius: '10px' },
      Dropdown: { borderRadius: '10px' },
      DataTable: { borderRadius: '10px' },
      Tabs: { tabBorderRadius: '8px' },
      Empty: {},
    }
  })

  // Keep the DOM class in sync whenever either the mode or the OS preference moves.
  if (typeof window !== 'undefined' && window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    const onChange = (e: MediaQueryListEvent) => {
      systemDark.value = e.matches
      if (mode.value === 'auto') applyThemeClass('auto')
    }
    if (mq.addEventListener) mq.addEventListener('change', onChange)
    else mq.addListener(onChange)
  }

  watch(isDark, () => applyThemeClass(mode.value), { immediate: true })

  return {
    mode,
    isDark,
    sidebarCollapsed,
    naiveTheme,
    naiveThemeOverrides,
    setMode,
    toggleMode,
    toggleSidebar,
  }
})
