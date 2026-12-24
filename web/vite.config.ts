import { defineConfig, type Plugin } from 'vite'
import { writeFileSync } from 'node:fs'
import { resolve } from 'node:path'
import vue from '@vitejs/plugin-vue'
import AutoImport from 'unplugin-auto-import/vite'
import Components from 'unplugin-vue-components/vite'
import { NaiveUiResolver } from 'unplugin-vue-components/resolvers'
import Icons from 'unplugin-icons/vite'
import IconsResolver from 'unplugin-icons/resolver'
import { mockPlugin } from './mock/plugin'
const backend = 'http://127.0.0.1:8096'

// `emptyOutDir: true` wipes dist, but Go embeds `///go:embed all:dist` and a clean
// checkout tracks web/dist/.gitkeep. Restore the placeholder after every build.
function keepDistGitkeep(): Plugin {
  return {
    name: 'keep-dist-gitkeep',
    closeBundle() {
      writeFileSync(resolve(__dirname, 'dist/.gitkeep'), '')
    },
  }
}

// Injected from package.json so the client version header can never drift.
import pkg from './package.json'

export default defineConfig(({ command }) => {
  // MOCK=1 only affects `vite dev`. Production builds never include fixtures.
  const mockEnabled = process.env.MOCK === '1' && command === 'serve'

  const proxy = {
    '/api': backend,
    '/emby': backend,
    '/health': backend,
    '/Items': backend,
    '/Videos': backend,
    '/Users': backend,
    '/System': backend,
    '/Sessions': backend,
  }

  return {
    define: {
      __APP_VERSION__: JSON.stringify(pkg.version),
    },
    plugins: [
      keepDistGitkeep(),
      vue(),
      AutoImport({
        imports: [
          'vue',
          'vue-router',
          'pinia',
          {
            'naive-ui': ['useMessage', 'useDialog', 'useNotification', 'useLoadingBar'],
          },
        ],
        dts: 'src/auto-imports.d.ts',
      }),
      Components({
        resolvers: [NaiveUiResolver(), IconsResolver({ prefix: 'i' })],
        dts: 'src/components.d.ts',
        dirs: ['src/components'],
        extensions: ['vue'],
        deep: false,
      }),
      Icons({ compiler: 'vue3' }),
      ...(mockEnabled ? [mockPlugin()] : []),
    ],
    server: {
      port: 5173,
      proxy: mockEnabled ? undefined : proxy,
    },
    build: {
      outDir: 'dist',
      emptyOutDir: true,
      sourcemap: false,
      rollupOptions: {
        output: {
          manualChunks(id: string) {
            // Only pin the framework runtime. Naive UI is intentionally left to
            // Rollup so each lazily-loaded route keeps its own component chunk.
            if (id.includes('node_modules/@vue/') || id.includes('node_modules/vue/')) return 'vue'
            return undefined
          },
        },
      },
    },
  }
})
