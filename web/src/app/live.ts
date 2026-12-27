import { useQueryClient, type QueryClient, type QueryKey } from '@tanstack/react-query'
import { useEffect } from 'react'
import { keys, type DocStatus, type Me } from '@/api'
import { patchDocument, refreshDocuments } from './documents'
import { flashFox, setFoxActivity } from './fox'

type DocumentEvent = { id: string; status: DocStatus; step?: string | null }

const FLUSH_MS = 250
/** While many documents come in, everything is refreshed at most this often. */
const GAP_MS = 1500
const MAX_RETRY_MS = 60_000
/** The empty key, which every query begins with. */
const EVERYTHING = '[]'

/**
 * Follows `/events` and marks the affected queries as old. Events carry only ids,
 * so the data always comes through the normal, access-checked routes.
 */
export function connectEvents(client: QueryClient, url = '/api/v1/events'): () => void {
  let source: EventSource | undefined
  let retry: ReturnType<typeof setTimeout> | undefined
  let flush: ReturnType<typeof setTimeout> | undefined
  let delay = 1000
  let missed = false
  let flushed = 0
  const changed = new Set<string>()
  const stale = new Map<string, QueryKey>()
  const working = new Set<string>()

  // Processing one document causes a burst of events; one refetch is enough for all.
  const invalidate = (...list: QueryKey[]) => {
    for (const k of list) stale.set(JSON.stringify(k), k)
    flush ??= setTimeout(() => {
      flush = undefined
      flushed = Date.now()
      if (stale.has(EVERYTHING)) {
        changed.clear()
        stale.clear()
        return void client.invalidateQueries()
      }
      if (changed.size) void refreshDocuments(client, [...changed])
      changed.clear()
      for (const queryKey of stale.values()) void client.invalidateQueries({ queryKey })
      stale.clear()
    }, Math.max(FLUSH_MS, flushed + GAP_MS - Date.now()))
  }

  const onDocument = (e: DocumentEvent) => {
    changed.add(e.id)
    if (e.status === 'processing' && working.has(e.id)) {
      // Usually only the step moved on, which is shown at once. But it may also have failed, which only the document says.
      const { step } = e
      if (step) patchDocument(client, e.id, (d) => (d.status === 'processing' ? { ...d, processing: { ...d.processing, step } } : d))
      return invalidate()
    }
    invalidate(keys.search(), keys.stats())
    if (e.status === 'processing') {
      flashFox('catch')
      working.add(e.id)
    } else if (working.delete(e.id)) {
      flashFox('joy')
      invalidate(keys.tips(), keys.deadlines(), keys.tags(), keys.correspondents())
    }
    setFoxActivity('processing', working.size ? 'read' : null)
  }

  const listen = <T,>(name: string, fn: (data: T) => void) =>
    source?.addEventListener(name, (e) => {
      try {
        fn(JSON.parse((e as MessageEvent<string>).data || '{}') as T)
      } catch {
        // A single malformed event must not end the stream.
      }
    })

  const connect = () => {
    source = new EventSource(url)
    source.onopen = () => {
      delay = 1000
      // Events during the gap are lost, so refresh everything that is on screen.
      if (missed) void client.invalidateQueries()
      missed = false
    }
    source.onerror = () => {
      missed = true
      // The browser reconnects by itself unless the server answered with an error.
      if (source?.readyState !== EventSource.CLOSED) return
      // Perhaps because this person may no longer come in, which ends the session.
      void client.invalidateQueries({ queryKey: keys.me() })
      clearTimeout(retry)
      retry = setTimeout(connect, delay)
      delay = Math.min(delay * 2, MAX_RETRY_MS)
    }
    listen<DocumentEvent>('document', onDocument)
    listen<{ count: number }>('inbox', ({ count }) => client.setQueryData<Me>(keys.me(), (me) => me && { ...me, inboxCount: count }))
    listen('job', () => invalidate(keys.jobs(), keys.stacks(), keys.duplicates(), keys.exports(), keys.adminStatus(), keys.fireflySuggestions()))
    listen<{ id: string }>('channel', ({ id }) => invalidate(keys.channels(), keys.tips(), keys.mails(id)))
    listen('deadline', () => invalidate(keys.deadlines(), keys.tips()))
    // Joining, leaving and sharing change what the user may see anywhere. Several shares at once come as several events.
    listen('membership', () => invalidate([]))
  }
  connect()

  return () => {
    clearTimeout(retry)
    clearTimeout(flush)
    source?.close()
    setFoxActivity('processing', null)
  }
}

export function useLiveEvents() {
  const client = useQueryClient()
  useEffect(() => connectEvents(client), [client])
}
