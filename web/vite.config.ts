import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'
import { BROWSERS } from './build/browsers.ts'
import { serviceWorker } from './build/service-worker.ts'
import { mockBackend } from './mock/plugin.ts'

const mock = process.env.VITE_MOCK === '1'
const backend = process.env.AKTENFUCHS_BACKEND ?? 'http://127.0.0.1:8080'
/** /mcp/connect is a page of ours. */
const proxied = ['/api', '^/mcp(?!/connect)', '/.well-known', '/calendar']

export default defineConfig({
  plugins: [react(), tailwindcss(), serviceWorker(), mockBackend(mock)],
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  server: {
    host: '127.0.0.1',
    proxy: mock ? undefined : Object.fromEntries(proxied.map((p) => [p, { target: backend }])),
  },
  preview: { host: '127.0.0.1' },
  // public/.gitkeep is copied into dist, so the Go embed always finds the directory.
  build: { outDir: 'dist', emptyOutDir: true, target: BROWSERS, chunkSizeWarningLimit: 700 },
  worker: { format: 'es' },
  test: {
    environment: 'happy-dom',
    include: ['src/**/*.test.{ts,tsx}', 'mock/**/*.test.ts'],
    setupFiles: ['src/test/setup.ts'],
  },
})
