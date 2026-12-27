import type { IncomingMessage, ServerResponse } from 'node:http'
import { Readable } from 'node:stream'
import type { ReadableStream as NodeStream } from 'node:stream/web'
import type { Connect, Plugin } from 'vite'
import { createMock } from './handler.ts'

/**
 * Serves the mock backend over real HTTP from the Vite dev and preview servers
 * when VITE_MOCK=1. Images, PDFs with range requests and event streams therefore
 * behave as in production, and no mock code can end up in the build.
 */
export function mockBackend(enabled: boolean): Plugin {
  const install = (middlewares: Connect.Server) => {
    if (!enabled) return
    const mock = createMock()
    middlewares.use((req: IncomingMessage, res: ServerResponse, next: () => void) => {
      if (!req.url?.startsWith('/api/v1') && !req.url?.startsWith('/__mock/')) return next()
      void serve(mock.handle, req, res)
    })
  }
  return {
    name: 'aktenfuchs-mock',
    configureServer: (server) => install(server.middlewares),
    configurePreviewServer: (server) => install(server.middlewares),
  }
}

async function serve(handle: (req: Request) => Promise<Response>, req: IncomingMessage, res: ServerResponse) {
  const abort = new AbortController()
  res.on('close', () => abort.abort())
  const hasBody = req.method !== 'GET' && req.method !== 'HEAD'
  const init: RequestInit & { duplex: 'half' } = {
    method: req.method,
    headers: Object.entries(req.headers).flatMap(([k, v]): [string, string][] => (typeof v === 'string' ? [[k, v]] : [])),
    body: hasBody ? (Readable.toWeb(req) as unknown as BodyInit) : undefined,
    signal: abort.signal,
    duplex: 'half',
  }
  const out = await handle(new Request(`http://localhost${req.url}`, init))
  res.writeHead(out.status, Object.fromEntries(out.headers))
  if (!out.body) return void res.end()
  Readable.fromWeb(out.body as unknown as NodeStream)
    .on('error', () => res.destroy())
    .pipe(res)
}
