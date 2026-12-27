import { randomId } from '@/lib/id'
import { useSyncExternalStore } from 'react'
import { ApiError } from '@/api'
import { CHANNEL, flush, incoming, SYNC_TAG, uploads, type Incoming, type QueueChange, type QueuedUpload, type UploadSource } from './store'

export type { Incoming, UploadSource } from './store'

/** What the upload page shows. `done` entries live only in memory, until the page is reloaded. */
export type UploadItem = {
  id: string
  filename: string
  size: number
  tenantId: string
  state: 'waiting' | 'sending' | 'done' | 'failed'
  error?: string
  documentId?: string
  duplicateOf?: string
  createdAt: number
}

let items: UploadItem[] = []
let userId: string | null = null
const listeners = new Set<() => void>()
const channel = typeof BroadcastChannel === 'undefined' ? null : new BroadcastChannel(CHANNEL)

function set(next: UploadItem[]) {
  items = next
  listeners.forEach((l) => l())
}
function apply(c: QueueChange) {
  if (c.type === 'queued') return void reload()
  if (c.type === 'removed') return set(items.filter((i) => i.id !== c.id))
  set(
    items.map((i) => {
      if (i.id !== c.id) return i
      if (c.type === 'done') return { ...i, state: 'done', error: undefined, documentId: c.documentId, duplicateOf: c.duplicateOf }
      if (c.type === 'failed') return { ...i, state: 'failed', error: c.error }
      return { ...i, state: c.type }
    }),
  )
}
function announce(c: QueueChange) {
  apply(c)
  channel?.postMessage(c)
}
channel?.addEventListener('message', (e: MessageEvent<QueueChange>) => apply(e.data))

const toItem = (u: QueuedUpload): UploadItem => ({
  id: u.id,
  filename: u.filename,
  size: u.file.size,
  tenantId: u.tenantId,
  state: u.error ? 'failed' : 'waiting',
  error: u.error,
  createdAt: u.createdAt,
})

async function reload() {
  if (!userId) return set([])
  const stored = await uploads.list(userId)
  const known = new Map(items.map((i) => [i.id, i]))
  const storedIds = new Set(stored.map((u) => u.id))
  set([...items.filter((i) => i.state === 'done' && !storedIds.has(i.id)), ...stored.map((u) => known.get(u.id) ?? toItem(u))])
}

/** Called by the shell when the user is known, comes back online or signs out. */
export async function startUploads(user: string | null) {
  if (userId !== user) items = []
  userId = user
  if (user) void incoming.removeOld().catch(() => undefined)
  await reload()
  if (user) await retryUploads()
}

export async function retryUploads() {
  if (!userId || !navigator.onLine) return
  await flush(userId, announce)
}

/**
 * Puts files into the queue and starts sending. Resolves once they are stored,
 * not once they are sent, so it works without a connection.
 */
export async function enqueueUploads(
  files: readonly File[],
  opts: { tenantId: string; aiPolicy?: 'standard' | 'none'; source?: UploadSource },
): Promise<string[]> {
  if (!userId) throw new ApiError(401, 'unauthorized', 'not signed in')
  const ids: string[] = []
  for (const file of files) {
    const id = randomId()
    await uploads.put({ id, userId, tenantId: opts.tenantId, aiPolicy: opts.aiPolicy, source: opts.source ?? 'upload', file, filename: file.name, createdAt: Date.now() })
    ids.push(id)
    channel?.postMessage({ type: 'queued', id } satisfies QueueChange)
  }
  await reload()
  void registerSync()
  void retryUploads()
  return ids
}

export async function removeUpload(id: string) {
  await uploads.remove(id)
  announce({ type: 'removed', id })
}

/** Tries a refused file again. */
export async function retryUpload(id: string) {
  const u = await uploads.get(id)
  if (!u) return
  await uploads.put({ ...u, error: undefined, tries: undefined })
  apply({ type: 'waiting', id })
  await retryUploads()
}

/** Tries everything once more, refused files too. Returns how many are still here. */
export async function sendAllUploads(): Promise<number> {
  if (!userId) return 0
  for (const u of await uploads.list(userId)) if (u.error) await uploads.put({ ...u, error: undefined, tries: undefined })
  await flush(userId, announce)
  return (await uploads.list(userId)).length
}

/** Deletes what has not been sent, on this device. */
export async function discardUploads() {
  if (userId) for (const { id } of await uploads.list(userId)) await removeUpload(id)
}

export function clearFinishedUploads() {
  set(items.filter((i) => i.state !== 'done'))
}

/** Keeps files for the upload page and returns the id for `/upload?incoming=<id>`. */
export async function stashIncoming(files: File[], source: UploadSource = 'upload'): Promise<string> {
  const id = randomId()
  await incoming.put({ id, files, source, createdAt: Date.now(), userId: userId ?? undefined })
  return id
}
export const takeIncoming = (id: string): Promise<Incoming | undefined> => incoming.take(id, userId)
/** When somebody signs out: files that were handed over but not looked at belong to nobody else. */
export const clearIncoming = () => incoming.clear()

export function useUploads(): UploadItem[] {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => listeners.delete(l)
    },
    () => items,
  )
}

type SyncRegistration = ServiceWorkerRegistration & { sync?: { register(tag: string): Promise<void> } }

async function registerSync() {
  if (!('serviceWorker' in navigator)) return
  const reg: SyncRegistration | undefined = await navigator.serviceWorker.getRegistration()
  // Chromium only. Elsewhere the shell retries on `online`, on focus and at start.
  await reg?.sync?.register(SYNC_TAG).catch(() => undefined)
}
