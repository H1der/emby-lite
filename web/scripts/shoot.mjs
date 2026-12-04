import { chromium } from 'playwright'
import { mkdirSync } from 'node:fs'

const BASE = process.env.BASE || 'http://localhost:5173'
const OUT = process.env.OUT || 'shots'
mkdirSync(OUT, { recursive: true })

const VIEWPORTS = [
  { name: 'phone', width: 390, height: 844 },
  { name: 'tablet', width: 820, height: 1180 },
  { name: 'laptop', width: 1440, height: 900 },
  { name: 'ultrawide', width: 2560, height: 1440 },
]

const THEMES = ['light', 'dark']

const ROUTES = [
  { name: 'login', path: '/login' },
  { name: 'home', path: '/' },
  { name: 'library', path: '/library/all' },
  { name: 'admin', path: '/admin' },
]

const browser = await chromium.launch()
const problems = []

for (const vp of VIEWPORTS) {
  for (const theme of THEMES) {
    const ctx = await browser.newContext({
      viewport: { width: vp.width, height: vp.height },
      deviceScaleFactor: 1,
    })
    // Seed auth + theme so protected routes render without a backend.
    await ctx.addInitScript(
      ([mode]) => {
        localStorage.setItem('emby_lite_theme', mode)
        localStorage.setItem('emby_lite_token', 'mock-token')
      },
      [theme],
    )
    const page = await ctx.newPage()
    const consoleErrors = []
    page.on('console', (m) => {
      if (m.type() === 'error') consoleErrors.push(m.text())
    })
    page.on('pageerror', (e) => consoleErrors.push('pageerror: ' + e.message))

    for (const route of ROUTES) {
      if (route.name === 'login' && theme !== 'light') continue
      await page.goto(BASE + route.path, { waitUntil: 'networkidle' }).catch(() => {})
      await page.waitForTimeout(700)
      const file = `${OUT}/${vp.name}-${theme}-${route.name}.png`
      await page.screenshot({ path: file, fullPage: false })
      const html = await page.content()
      // Cheap health probes: did the app mount, did it fall into an error state?
      if (!html.includes('id="app"')) problems.push(`${file}: no #app`)
      if (html.includes('首页数据加载失败')) problems.push(`${file}: home error state`)
      if (html.includes('媒体库加载失败')) problems.push(`${file}: library error state`)
      if (consoleErrors.length) problems.push(`${file}: console -> ${consoleErrors.slice(0, 3).join(' | ')}`)
    }
    await ctx.close()
  }
}

await browser.close()
console.log(problems.length ? 'PROBLEMS:\n' + problems.join('\n') : 'OK: no problems detected')
