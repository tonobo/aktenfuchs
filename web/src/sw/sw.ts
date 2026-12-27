import { CHANNEL, flush, incoming, SYNC_TAG } from '../lib/upload/store'

/**
 * Hand-written service worker: offline app shell, upload queue, share target, push.
 * It never caches anything below /api: answers belong to one person and may be
 * revoked at any time.
 */
declare const self: ServiceWorkerGlobalScope
declare const __FILES__: string[]
declare const __VERSION__: string

type SyncEvent = ExtendableEvent & { tag: string }
type PushPayload = { title: string; body?: string; url?: string; tag?: string }

const CACHE = `af-shell-${__VERSION__}`
const FILES = new Set(__FILES__)
const SERVER_PATHS = /^\/(api|mcp|calendar|healthz|readyz|metrics|\.well-known|__mock)(\/|$)/

self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE).then((c) => c.addAll(__FILES__.map((f) => new Request(f, { cache: 'reload' })))))
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      // Tabs that keep running the version before still need its files.
      const before = (await caches.keys()).filter((name) => name.startsWith('af-shell-') && name !== CACHE).at(-1)
      for (const name of await caches.keys()) if (name.startsWith('af-shell-') && name !== CACHE && name !== before) await caches.delete(name)
      await self.clients.claim()
    })(),
  )
})

self.addEventListener('message', (event) => {
  // The page asks the user first, so nobody loses a half-filled form to a reload.
  if (event.data === 'skip-waiting') void self.skipWaiting()
})

self.addEventListener('fetch', (event) => {
  const { request } = event
  const url = new URL(request.url)
  if (url.origin !== self.location.origin || SERVER_PATHS.test(url.pathname)) return
  if (request.method === 'POST' && url.pathname === '/share-target') return event.respondWith(receiveShare(request))
  if (request.method !== 'GET') return
  if (request.mode === 'navigate') return event.respondWith(fromShell('/index.html', request))
  if (url.pathname.startsWith('/assets/') && !FILES.has(url.pathname)) return event.respondWith(caches.match(request).then((found) => found ?? fetch(request)))
  if (FILES.has(url.pathname)) event.respondWith(fromShell(url.pathname, request))
})

async function fromShell(path: string, request: Request): Promise<Response> {
  return (await (await caches.open(CACHE)).match(path)) ?? fetch(request)
}

async function receiveShare(request: Request): Promise<Response> {
  try {
    const form = await request.formData()
    const files = form.getAll('files').filter((f): f is File => f instanceof File && f.size > 0)
    const id = crypto.randomUUID()
    await incoming.removeOld()
    const text = (name: string) => {
      const value = form.get(name)
      return typeof value === 'string' && value !== '' ? value : undefined
    }
    await incoming.put({ id, files, title: text('title'), text: text('text') ?? text('url'), source: 'share_target', createdAt: Date.now() })
    return Response.redirect(`/upload?incoming=${id}`, 303)
  } catch {
    return Response.redirect('/upload?incoming=failed', 303)
  }
}

self.addEventListener('sync', ((event: SyncEvent) => {
  if (event.tag === SYNC_TAG) event.waitUntil(sendQueue())
}) as EventListener)

async function sendQueue() {
  const res = await fetch('/api/v1/me', { credentials: 'same-origin' })
  if (res.status === 401) return
  if (!res.ok) throw new Error(`me: ${res.status}`)
  const { user } = (await res.json()) as { user: { id: string } }
  const channel = new BroadcastChannel(CHANNEL)
  try {
    // A rejected promise tells the browser to try again later.
    if (!(await flush(user.id, (c) => channel.postMessage(c)))) throw new Error('uploads waiting')
  } finally {
    channel.close()
  }
}

self.addEventListener('push', (event) => {
  let data: PushPayload = { title: 'aktenfuchs' }
  try {
    data = { ...data, ...(event.data?.json() as PushPayload) }
  } catch {
    // Keep the plain title: browsers require a visible notification for every push.
  }
  event.waitUntil(
    self.registration.showNotification(data.title, { body: data.body, tag: data.tag, icon: '/icons/icon-192.png', data: { url: data.url ?? '/inbox' } }),
  )
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const target = new URL((event.notification.data as { url: string }).url, self.location.origin)
  if (target.origin !== self.location.origin) return
  event.waitUntil(
    (async () => {
      const [client] = await self.clients.matchAll({ type: 'window' })
      if (!client) return void (await self.clients.openWindow(target.href))
      await client.focus()
      await client.navigate(target.href)
    })(),
  )
})
