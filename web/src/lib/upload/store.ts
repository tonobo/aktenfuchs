/**
 * Upload queue in IndexedDB, shared by the page and the service worker.
 * No DOM-only APIs here: both sides import this file.
 */
export type UploadSource = 'upload' | 'share_target' | 'camera'
export type QueuedUpload = {
  id: string
  /** Only this user's session may send it: another person can sign in on the same device. */
  userId: string
  tenantId: string
  aiPolicy?: 'standard' | 'none'
  source: UploadSource
  file: Blob
  filename: string
  createdAt: number
  /** Set when the server refused the file. Waiting entries have none. */
  error?: string
  /** How often the server failed at this file. */
  tries?: number
}
/** Files handed over by the system share sheet or by drag and drop, waiting for the upload page. */
export type Incoming = { id: string; files: File[]; title?: string; text?: string; source: UploadSource; createdAt: number; /** Unknown for the share sheet. */ userId?: string }

/** Handed over files that nobody picked up do not stay on the device. */
const KEEP_INCOMING_MS = 86_400_000

export type QueueChange =
  | { type: 'queued'; id: string }
  | { type: 'sending'; id: string }
  | { type: 'waiting'; id: string }
  | { type: 'done'; id: string; documentId?: string; duplicateOf?: string }
  | { type: 'failed'; id: string; error: string }
  | { type: 'removed'; id: string }

export const SYNC_TAG = 'af-uploads'
export const CHANNEL = 'af-uploads'
const LOCK = 'af-uploads'
/** So often the server may fail at a file before people are asked to look at it. */
const MOST_TRIES = 5
/** So many files in a row, and it is the server that has a problem, not a file. */
const IN_A_ROW = 3

let opening: Promise<IDBDatabase> | undefined
function open(): Promise<IDBDatabase> {
  opening ??= new Promise((resolve, reject) => {
    const req = indexedDB.open('aktenfuchs', 1)
    req.onupgradeneeded = () => {
      req.result.createObjectStore('uploads', { keyPath: 'id' })
      req.result.createObjectStore('incoming', { keyPath: 'id' })
    }
    req.onsuccess = () => {
      // Let a newer version upgrade instead of blocking it.
      req.result.onversionchange = () => {
        req.result.close()
        opening = undefined
      }
      resolve(req.result)
    }
    req.onerror = () => {
      opening = undefined
      reject(req.error ?? new Error('indexedDB'))
    }
  })
  return opening
}

async function run<R>(store: 'uploads' | 'incoming', mode: IDBTransactionMode, fn: (s: IDBObjectStore) => IDBRequest<R>): Promise<R> {
  const db = await open()
  return new Promise((resolve, reject) => {
    const tx = db.transaction(store, mode)
    const req = fn(tx.objectStore(store))
    tx.oncomplete = () => resolve(req.result)
    tx.onerror = () => reject(tx.error ?? new Error('indexedDB'))
    tx.onabort = () => reject(tx.error ?? new Error('indexedDB'))
  })
}

export const uploads = {
  put: (u: QueuedUpload) => run('uploads', 'readwrite', (s) => s.put(u)),
  remove: (id: string) => run('uploads', 'readwrite', (s) => s.delete(id)),
  get: (id: string) => run<QueuedUpload | undefined>('uploads', 'readonly', (s) => s.get(id) as IDBRequest<QueuedUpload | undefined>),
  async list(userId: string): Promise<QueuedUpload[]> {
    const all = await run<QueuedUpload[]>('uploads', 'readonly', (s) => s.getAll() as IDBRequest<QueuedUpload[]>)
    return all.filter((u) => u.userId === userId).sort((a, b) => a.createdAt - b.createdAt)
  },
}

const isOld = (i: Incoming) => Date.now() - i.createdAt > KEEP_INCOMING_MS
/** Never another person's, and nothing that was forgotten here. */
export const isFor = (i: Incoming, userId: string | null) => !isOld(i) && (i.userId === undefined || i.userId === userId)

export const incoming = {
  put: (i: Incoming) => run('incoming', 'readwrite', (s) => s.put(i)),
  /** Reads a batch and removes it, so a reload of the page does not add the files twice. */
  async take(id: string, userId: string | null): Promise<Incoming | undefined> {
    const found = await run<Incoming | undefined>('incoming', 'readonly', (s) => s.get(id) as IDBRequest<Incoming | undefined>)
    if (!found) return undefined
    await run('incoming', 'readwrite', (s) => s.delete(id))
    return isFor(found, userId) ? found : undefined
  },
  async removeOld() {
    const all = await run<Incoming[]>('incoming', 'readonly', (s) => s.getAll() as IDBRequest<Incoming[]>)
    for (const i of all) if (isOld(i)) await run('incoming', 'readwrite', (s) => s.delete(i.id))
  },
  clear: () => run('incoming', 'readwrite', (s) => s.clear()),
}

type SendResult = { documentId?: string; duplicateOf?: string; error?: string }
export type Send = (u: QueuedUpload) => Promise<SendResult | 'later' | 'broken'>

/**
 * Sends one file. `later` means: keep it and try again (offline, signed out, server busy).
 * `broken`: the server failed at it, maybe because of this very file.
 */
export const sendUpload: Send = async (u) => {
  const form = new FormData()
  form.append('file', u.file, u.filename)
  form.append('tenantId', u.tenantId)
  form.append('source', u.source)
  if (u.aiPolicy) form.append('aiPolicy', u.aiPolicy)
  let res: Response
  try {
    res = await fetch('/api/v1/documents', { method: 'POST', body: form, credentials: 'same-origin' })
  } catch {
    return 'later'
  }
  if (res.status === 401 || res.status === 429 || res.status > 500) return 'later'
  try {
    const body = (await res.json()) as { items?: SendResult[]; error?: { code?: string } }
    if (res.status === 500) return 'broken'
    if (!res.ok) return { error: body.error?.code ?? 'unknown' }
    return body.items?.[0] ?? { error: 'unknown' }
  } catch {
    return res.ok || res.status === 500 ? 'later' : { error: res.status === 413 ? 'too_large' : 'unknown' }
  }
}

/** Whether the server works for something else. Only then a file may be to blame. */
export const serverWorks = () => fetch('/api/v1/me', { credentials: 'same-origin' }).then((res) => res.ok, () => false)

/**
 * Sends all waiting files of a user, one after the other. A Web Lock keeps the
 * page and the service worker from sending the same file twice.
 * A file that the server fails at does not hold up the ones behind it.
 * Returns true when nothing is left to retry.
 */
export async function flush(userId: string, notify: (c: QueueChange) => void, send: Send = sendUpload, works = serverWorks): Promise<boolean> {
  const work = async () => {
    let left = false
    /** Files that the server failed at one after the other, as they were before. */
    let row: QueuedUpload[] = []
    for (const { id } of (await uploads.list(userId)).filter((u) => !u.error)) {
      // Read again: the user may have removed it while an earlier file was on its way.
      const u = await uploads.get(id)
      if (!u) continue
      notify({ type: 'sending', id })
      const result = await send(u)
      if (result === 'later') {
        notify({ type: 'waiting', id })
        return false
      }
      if (result === 'broken') {
        row.push(u)
        if (row.length >= IN_A_ROW || !(await works())) {
          // The files are not to blame, so this does not count for any of them.
          for (const x of row) {
            if (await uploads.get(x.id)) await uploads.put(x)
            notify({ type: 'waiting', id: x.id })
          }
          return false
        }
        const tries = (u.tries ?? 0) + 1
        const error = tries < MOST_TRIES ? undefined : 'internal'
        await uploads.put({ ...u, tries, error })
        notify(error ? { type: 'failed', id, error } : { type: 'waiting', id })
        left ||= !error
        continue
      }
      row = []
      if (result.error) {
        await uploads.put({ ...u, error: result.error })
        notify({ type: 'failed', id, error: result.error })
        continue
      }
      await uploads.remove(id)
      notify({ type: 'done', id, documentId: result.documentId, duplicateOf: result.duplicateOf })
    }
    return !left
  }
  return navigator.locks ? navigator.locks.request(LOCK, work) : work()
}
