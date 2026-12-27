import { useCallback, useEffect, useRef } from 'react'
import type { ScanPage, Shot } from './pictures'

/**
 * Keeps the pages of an open scan on the device, because a phone may drop the page to free
 * memory while another app is in front. They leave when the scan is sent or discarded.
 */

type KeptPage = Omit<ScanPage, 'photo' | 'sheet'> & { userId: string; at: number; photo: Omit<Shot, 'url'>; sheet: Omit<Shot, 'url'> }
/** The order of the pages, once for each person. */
type KeptScan = { userId: string; ids: string[]; at: number }

/** Nobody comes back to a scan after so long, and pictures of letters must not stay for ever. */
const KEEP_MS = 7 * 86_400_000
const LOCK = 'af-scan'

// A database of its own: a new version of the other one would lock out older tabs and the service worker.
let opening: Promise<IDBDatabase> | undefined
const open = () => (opening ??= new Promise<IDBDatabase>((resolve, reject) => {
  const req = indexedDB.open('aktenfuchs-scan', 1)
  req.onupgradeneeded = () => {
    req.result.createObjectStore('pages', { keyPath: 'id' })
    req.result.createObjectStore('scans', { keyPath: 'userId' })
  }
  req.onsuccess = () => resolve(req.result)
  req.onerror = () => {
    opening = undefined
    reject(req.error ?? new Error('indexedDB'))
  }
}))

async function run<R = void>(mode: IDBTransactionMode, fn: (pages: IDBObjectStore, scans: IDBObjectStore) => IDBRequest<R> | void): Promise<R | undefined> {
  const db = await open()
  return new Promise((resolve, reject) => {
    const tx = db.transaction(['pages', 'scans'], mode)
    const req = fn(tx.objectStore('pages'), tx.objectStore('scans'))
    tx.oncomplete = () => resolve(req ? req.result : undefined)
    tx.onerror = tx.onabort = () => reject(tx.error ?? new Error('indexedDB'))
  })
}

const bare = ({ blob, width, height }: Shot) => ({ blob, width, height })
const shot = (s: Omit<Shot, 'url'>): Shot => ({ ...s, url: URL.createObjectURL(s.blob) })

export const scans = {
  /** The pages of this person's open scan. Also removes what was forgotten here, whoever took it. */
  load: async (userId: string): Promise<ScanPage[]> => {
    const pages = (await run('readonly', (p) => p.getAll() as IDBRequest<KeptPage[]>)) ?? []
    const all = (await run('readonly', (_, s) => s.getAll() as IDBRequest<KeptScan[]>)) ?? []
    const old = Date.now() - KEEP_MS
    const ids = all.find((s) => s.userId === userId && s.at > old)?.ids ?? []
    const mine = ids.flatMap((id) => pages.find((p) => p.id === id && p.userId === userId) ?? [])
    await run('readwrite', (p, s) => {
      for (const x of pages) if (x.at <= old || (x.userId === userId && !mine.includes(x))) p.delete(x.id)
      for (const x of all) if (x.at <= old) s.delete(x.userId)
    })
    return mine.map(({ userId: _u, at: _a, photo, sheet, ...page }) => ({ ...page, photo: shot(photo), sheet: shot(sheet) }))
  },
  save: async (userId: string, ids: string[], changed: ScanPage[], gone: string[]) => {
    const at = Date.now()
    await run('readwrite', (p, s) => {
      for (const x of changed) p.put({ ...x, userId, at, photo: bare(x.photo), sheet: bare(x.sheet) } satisfies KeptPage)
      for (const id of gone) p.delete(id)
      if (ids.length) s.put({ userId, ids, at } satisfies KeptScan)
      else s.delete(userId)
    })
  },
}

/** Follows the pages and gives back what is still there from last time. The returned function ends the scan. */
export function useKept(userId: string, pages: ScanPage[], onFound: (pages: ScanPage[]) => void): () => Promise<void> {
  const saved = useRef<ScanPage[] | null>(null)
  const latest = useRef({ pages, onFound })
  // One after the other, so that an older state never comes last.
  const line = useRef(Promise.resolve())

  const store = useCallback((next: ScanPage[]) => {
    line.current = line.current.then(async () => {
      const before = saved.current
      if (!before || (before.length === next.length && before.every((p, i) => p === next[i]))) return
      await scans.save(userId, next.map((p) => p.id), next.filter((p) => !before.includes(p)), before.filter((p) => !next.some((x) => x.id === p.id)).map((p) => p.id))
      saved.current = next
      // Without storage the pages live as long as the page does.
    }).catch(() => undefined)
    return line.current
  }, [userId])

  useEffect(() => {
    latest.current = { pages, onFound }
    void store(pages)
  }, [pages, onFound, store])

  useEffect(() => {
    const over = new AbortController()
    // Another tab may have a scan open. This one waits for it to be over.
    const work = async () => {
      if (over.signal.aborted) return
      const found = await scans.load(userId)
      if (over.signal.aborted) return
      saved.current = found
      if (found.length) latest.current.onFound(found)
      else void store(latest.current.pages)
      await new Promise((resolve) => over.signal.addEventListener('abort', resolve))
    }
    const { locks } = navigator as { locks?: LockManager }
    void (locks ? locks.request(LOCK, { signal: over.signal }, work) : work()).catch(() => undefined)
    return () => {
      over.abort()
      saved.current = null
    }
  }, [userId, store])

  return useCallback(() => store([]), [store])
}
