import { defineConfig, loadEnv } from 'vite'
import react from '@vitejs/plugin-react'
import { VitePWA } from 'vite-plugin-pwa'

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, '.', '')
  const target = env.VITE_API_BASE || 'http://localhost:9089'
  // Stamp the build date so the sidebar footer can show "v1.2.3 · 2026-05-15"
  // without needing a pre-build script that mutates a source file. The
  // VERSION itself comes from web/package.json (bumped by
  // `make release-{patch,minor,major}` — see web/src/version.ts).
  const buildDate = new Date().toISOString().slice(0, 10)
  return {
    define: {
      __FOLDEX_BUILD_DATE__: JSON.stringify(buildDate),
    },
    resolve: {
      // TipTap's ProseMirror peers otherwise install a second prosemirror-model.
      // Enter then throws "multiple versions of prosemirror-model were loaded"
      // because Fragment rejects a node built by the other copy.
      dedupe: [
        'prosemirror-commands',
        'prosemirror-dropcursor',
        'prosemirror-gapcursor',
        'prosemirror-history',
        'prosemirror-inputrules',
        'prosemirror-keymap',
        'prosemirror-model',
        'prosemirror-schema-list',
        'prosemirror-state',
        'prosemirror-tables',
        'prosemirror-transform',
        'prosemirror-view',
      ],
    },
    plugins: [
      react(),
      VitePWA({
        // injectManifest hands us full control of the SW (web/src/sw.ts).
        // Required because the SW now handles Web Push (`push` +
        // `notificationclick` listeners) on top of the precache + runtime
        // strategies — generateSW can't express custom event handlers.
        strategies: 'injectManifest',
        srcDir: 'src',
        filename: 'sw.ts',
        registerType: 'autoUpdate',
        injectRegister: 'auto',
        manifestFilename: 'manifest.webmanifest',
        manifest: {
          name: 'Foldex',
          short_name: 'Foldex',
          description:
            'Self-hosted bookmark manager with rich tagging, nestable folders, click tracking and visual URL previews.',
          start_url: '/',
          scope: '/',
          display: 'standalone',
          orientation: 'any',
          background_color: '#F5F4FB',
          theme_color: '#6366F1',
          lang: 'en',
          categories: ['productivity', 'utilities'],
          prefer_related_applications: false,
          icons: [
            { src: '/favicon.svg', sizes: 'any', type: 'image/svg+xml', purpose: 'any' },
            { src: '/favicon.svg', sizes: 'any', type: 'image/svg+xml', purpose: 'maskable' },
          ],
        },
        // Inject the precache manifest into web/src/sw.ts. The runtime
        // caching strategy and push handlers live in sw.ts directly — see
        // its top-of-file rationale for why we don't depend on workbox-*
        // runtime packages.
        injectManifest: {
          globPatterns: ['**/*.{js,css,html,svg,png,webp,jpg,jpeg,gif,woff2}'],
          globIgnores: ['**/*.map'],
        },
        devOptions: {
          // Disable in `vite dev` — the SW caches stale chunks and makes
          // HMR feel broken. Production builds get the full PWA.
          enabled: false,
        },
      }),
    ],
    server: {
      host: env.VITE_DEV_LAN === '1' ? '0.0.0.0' : '127.0.0.1',
      port: 9088,
      proxy: {
        // A plain `/n` prefix also captures Vite's `/node_modules` imports.
        '^/(?:api|go|n)(?:/|$)': { target, changeOrigin: true },
      },
    },
    build: {
      // Sourcemaps in prod cost ~30-40% of bundle size, but for a self-hosted
      // single-user app the trade-off is worth it: ErrorBoundary stack traces
      // map back to real source lines (React #300 et al become actionable).
      sourcemap: true,
      rolldownOptions: {
        output: {
          manualChunks(id: string) {
            if (!id.includes('node_modules')) return
            // Tiptap/ProseMirror are only reachable through NoteDialog's dynamic
            // import — leave them out of the eager vendor buckets below (in
            // particular, `@tiptap/react`'s path matches the `/react` rule and
            // would otherwise get pulled into vendor-react, which loads on
            // every page view regardless of whether a note is ever opened).
            // Returning undefined lets rolldown keep it colocated with its
            // sole importer's async chunk.
            if (id.includes('@tiptap') || id.includes('prosemirror')) return
            // React's CJS-interop satellites must share vendor-react's chunk.
            // When rolldown resolves their CommonJS `require('react')` against
            // a different chunk, it duplicates a whole React copy into the
            // importer's chunk instead of importing it — two React instances
            // and top-level evaluation order that crashes at boot.
            if (id.includes('use-sync-external-store') || id.includes('/scheduler/')) {
              return 'vendor-react'
            }
            if (id.includes('@mui') || id.includes('@emotion')) return 'vendor-mui'
            // axios stays colocated with src/api/client.ts (its only importer).
            // Grouping it here made vendor-query and the client chunk import
            // each other (client needs axios, vendor-query needed rolldown's
            // interop helpers emitted into the client chunk) — a cross-chunk
            // cycle whose top-level evaluation order left the helper binding
            // undefined at boot ("e is not a function", white screen).
            if (id.includes('@tanstack')) return 'vendor-query'
            if (id.includes('/react')) return 'vendor-react'
          },
        },
      },
    },
  }
})
