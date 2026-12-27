import type { InfiniteData, Query, QueryClient } from '@tanstack/react-query'
import { api, ApiError, keys, queries, type Document, type DocumentDetail, type DocumentFilter, type DocStatus, type List } from '@/api'

export type DocumentLists = InfiniteData<List<Document>>

/** Same rule as the server: no status means everything but the trash and the parts of stacks, the inbox includes processing. */
export const listShows = (filter: DocumentFilter | undefined, status: DocStatus) =>
  filter?.status ? filter.status === status || (filter.status === 'inbox' && status === 'processing') : status !== 'trashed' && status !== 'part'

/** A list with so many pages is never fetched again as a whole. It is kept right piece by piece. */
export const isLarge = (data: unknown) => ((data as DocumentLists | undefined)?.pages?.length ?? 0) > 3
/** Beyond this many changes, asking for each document costs more than the pages. */
const MOST = 30

/** Changes a document wherever it is in the cache. */
export function patchDocument(client: QueryClient, id: string, fn: <D extends Document>(d: D) => D) {
  client.setQueryData<DocumentDetail>(keys.document(id), (d) => d && fn(d))
  client.setQueriesData<DocumentLists>({ queryKey: keys.documentLists() }, (data) =>
    data?.pages.some((p) => p.items.some((d) => d.id === id)) ? { ...data, pages: data.pages.map((p) => ({ ...p, items: p.items.map((d) => (d.id === id ? fn(d) : d)) })) } : data)
}

/** Fetches what these documents may have changed: themselves and the lists, but of large lists only the documents. */
export async function refreshDocuments(client: QueryClient, ids: readonly string[]) {
  const large = ids.length > MOST ? [] : client.getQueryCache().findAll({ queryKey: keys.documentLists() }).filter((q) => isLarge(q.state.data))
  const changed = new Set(ids)
  const [, kind] = keys.document('')
  const pieces = large.length > 0
  const rest = client.invalidateQueries({
    queryKey: keys.documents(),
    // Large lists and, where they exist, the documents themselves are fetched below.
    predicate: (q) => !large.includes(q) && (q.queryKey[1] !== kind || (changed.has(String(q.queryKey[2])) && (!pieces || q.queryKey.length > 3))),
  })
  if (!pieces) return rest
  const docs = await Promise.all(ids.map(async (id): Promise<[string, DocumentDetail | null | undefined]> => {
    try {
      return [id, await client.fetchQuery({ ...queries.document(id), staleTime: 0 })]
    } catch (err) {
      // Gone, or no longer shared. After any other failure the lists keep what they have.
      return [id, err instanceof ApiError && err.code === 'not_found' ? null : undefined]
    }
  }))
  await Promise.all([rest, ...large.map((q) => patchLarge(client, q, new Map(docs)))])
}

async function patchLarge(client: QueryClient, query: Query, docs: ReadonlyMap<string, DocumentDetail | null | undefined>) {
  const filter = query.queryKey[2] as DocumentFilter | undefined
  const before = query.state.data as DocumentLists
  const known = new Set(before.pages.flatMap((p) => p.items.map((d) => d.id)))
  const shown = (d: DocumentDetail) => listShows(filter, d.status)
  // Only the server knows whether a new document fits the filters. The usual orders put it first.
  const maybeNew = [...docs].some(([id, d]) => d && !known.has(id) && shown(d))
  const first = maybeNew ? await api.documents.list({ ...filter, limit: 50 }).catch(() => null) : null
  client.setQueryData<DocumentLists>(query.queryKey, (data) => {
    if (!data) return data
    let removed = 0
    const pages = data.pages.map((p) => ({
      ...p,
      items: p.items.flatMap((d) => {
        const next = docs.get(d.id)
        if (next === undefined) return [d]
        if (next && shown(next)) return [asListed(d, next)]
        removed++
        return []
      }),
    }))
    const present = new Set(pages.flatMap((p) => p.items.map((d) => d.id)))
    const added = first?.items.filter((d) => docs.has(d.id) && !present.has(d.id)) ?? []
    if (pages[0]) pages[0].items = [...added, ...pages[0].items]
    return { ...data, pages: pages.map((p) => ({ ...p, total: first?.total ?? p.total - removed })) }
  })
}

/** The new values without what only the detail route knows. */
function asListed(old: Document, next: DocumentDetail): Document {
  const { suggestions: _s, files: _f, links: _l, shares: _h, history: _y, ...doc } = next
  return { ...old, ...doc, processing: doc.processing }
}
