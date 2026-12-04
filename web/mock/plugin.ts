import type { Plugin, Connect } from 'vite'
import { readFileSync, existsSync } from 'node:fs'
import { resolve, dirname } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))

interface Route {
  match: RegExp
  file: string
  method?: string
}

/**
 * Dev-only fixture server. Enabled with `MOCK=1 pnpm dev`; production builds
 * never include this plugin, so `pnpm build` output is byte-identical to a real
 * backend deployment.
 */
const ROUTES: Route[] = [
  { match: /^\/api\/web\/bootstrap/, file: 'bootstrap.json' },
  { match: /^\/api\/web\/home/, file: 'home.json' },
  { match: /^\/emby\/Users\/Me/, file: 'me.json' },
  { match: /^\/emby\/Users\/[^/]+\/Views/, file: 'views.json' },
  { match: /^\/emby\/Items\/Filters/, file: 'filters.json' },
  { match: /^\/emby\/Users\/[^/]+\/Items/, file: 'items.json' },
  { match: /^\/emby\/Items\/[^/]+\/PlaybackInfo/, file: 'playback.json' },
  { match: /^\/api\/web\/external-play/, file: 'external-play.json' },
  { match: /^\/api\/web\/intro/, file: 'intro.json' },
  // Order matters: the marker sub-routes must win over the bare list route.
  { match: /^\/api\/admin\/introskip\/config/, file: 'admin-introskip-config.json' },
  { match: /^\/api\/admin\/intro-markers\/targets/, file: 'admin-intro-marker-targets.json' },
  { match: /^\/api\/admin\/intro-markers\/sources/, file: 'admin-intro-marker-sources.json' },
  { match: /^\/api\/admin\/intro-markers\/seasons/, file: 'admin-intro-marker-seasons.json' },
  { match: /^\/api\/admin\/intro-markers/, file: 'admin-intro-markers.json' },
  { match: /^\/api\/admin\/libraries/, file: 'admin-libraries.json' },
  { match: /^\/api\/admin\/users/, file: 'admin-users.json' },
  { match: /^\/api\/admin\/tasks/, file: 'admin-tasks.json' },
  { match: /^\/api\/admin\/directories/, file: 'admin-directories.json' },
]

function fixture(name: string): string {
  const p = resolve(here, 'fixtures', name)
  return existsSync(p) ? readFileSync(p, 'utf-8') : '{}'
}

export function mockPlugin(): Plugin {
  return {
    name: 'emby-lite-mock',
    apply: 'serve',
    configureServer(server) {
      server.middlewares.use(((req, res, next) => {
        const url = (req.url || '').split('?')[0]
        // SSE endpoint must stay open or the shell will look dead.
        if (url.startsWith('/api/admin/tasks/events')) {
          res.writeHead(200, {
            'Content-Type': 'text/event-stream',
            'Cache-Control': 'no-cache',
            Connection: 'keep-alive',
          })
          res.write(': mock\n\n')
          return
        }
        // Deterministic placeholder artwork so poster/backdrop layout is real.
        if (/^\/emby\/Items\/[^/]+\/Images\//.test(url)) {
          const seed = (url.match(/Items\/([^/]+)/) || [])[1] || 'x'
          const hue = (seed.split('').reduce((a, c) => a + c.charCodeAt(0), 0) * 7) % 360
          const isBackdrop = url.includes('/Images/Backdrop')
          const w = isBackdrop ? 1440 : 360
          const h = isBackdrop ? 810 : 540
          const svg =
            '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '">' +
            '<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1">' +
            '<stop offset="0%" stop-color="hsl(' + hue + ',55%,38%)"/>' +
            '<stop offset="100%" stop-color="hsl(' + ((hue + 60) % 360) + ',50%,22%)"/>' +
            '</linearGradient></defs>' +
            '<rect width="100%" height="100%" fill="url(#g)"/>' +
            '<text x="50%" y="50%" fill="rgba(255,255,255,.55)" font-size="' + Math.round(w / 9) +
            '" font-family="sans-serif" text-anchor="middle" dominant-baseline="middle">' + seed.slice(0, 8) + '</text>' +
            '</svg>'
          res.setHeader('Content-Type', 'image/svg+xml')
          res.setHeader('Cache-Control', 'public, max-age=3600')
          res.end(svg)
          return
        }
        const hit = ROUTES.find((r) => r.match.test(url))
        if (!hit) return next()
        res.setHeader('Content-Type', 'application/json; charset=utf-8')
        res.end(fixture(hit.file))
      }) as Connect.NextHandleFunction)
    },
  }
}
