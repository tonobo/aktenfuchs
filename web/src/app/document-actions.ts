import { useMutation, useQueryClient, type QueryClient, type QueryKey } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { api, keys, type DocumentDetail, type DocumentFilter, type DocStatus, type Me } from '@/api'
import { toast, toastError, toastUndo } from '@/ui/toast'
import { listShows, refreshDocuments, type DocumentLists } from './documents'
import { flashFox } from './fox'
import { inOrder } from './writes'

const STATUS = ['document-status']
/** Documents to fetch once nothing is on its way: until then the server would bring back what has left the list. */
const stale = new Set<string>()

function setStatus(client: QueryClient, ids: string[], status: DocStatus) {
  const before: [QueryKey, unknown][] = [...client.getQueriesData({ queryKey: keys.documents() }), [keys.me(), client.getQueryData(keys.me())]]
  let leftInbox = 0
  const seen = new Set<string>()
  for (const [key, data] of client.getQueriesData<DocumentLists>({ queryKey: keys.documentLists() })) {
    if (!data?.pages) continue
    const stays = listShows(key[2] as DocumentFilter | undefined, status)
    let removed = 0
    const pages = data.pages.map((p) => ({
      ...p,
      items: p.items.flatMap((d) => {
        if (!ids.includes(d.id)) return [d]
        if (d.status === 'inbox' && !seen.has(d.id)) leftInbox++
        seen.add(d.id)
        if (stays) return [{ ...d, status }]
        removed++
        return []
      }),
    }))
    client.setQueryData<DocumentLists>(key, { ...data, pages: pages.map((p) => ({ ...p, total: p.total - removed })) })
  }
  for (const id of ids) client.setQueryData<DocumentDetail>(keys.document(id), (d) => d && { ...d, status })
  if (status !== 'inbox') client.setQueryData<Me>(keys.me(), (me) => me && { ...me, inboxCount: Math.max(0, me.inboxCount - leftInbox) })
  return before
}

/**
 * Puts only these documents back to what they were: others may have been filed since,
 * and without a connection no list will be fetched that would correct it.
 */
function takeBack(client: QueryClient, ids: string[], before: [QueryKey, unknown][]) {
  let inbox = 0
  for (const [key, old] of before) {
    const lists = (old as DocumentLists | undefined)?.pages ? (old as DocumentLists) : undefined
    if (!lists) continue
    client.setQueryData<DocumentLists>(key, (now) => {
      if (!now) return lists
      const present = new Map(now.pages.flatMap((p) => p.items).map((d) => [d.id, d]))
      const known = new Set(lists.pages.flatMap((p) => p.items).map((d) => d.id))
      const back = lists.pages.flatMap((p) => p.items).filter((d) => ids.includes(d.id) && !present.has(d.id)).length
      const pages = lists.pages.map((p) => ({ ...p, total: (now.pages[0]?.total ?? p.total) + back, items: p.items.flatMap((d) => (ids.includes(d.id) ? [d] : (present.get(d.id) ?? []))) }))
      const added = [...present.values()].filter((d) => !known.has(d.id))
      return { ...now, pageParams: lists.pageParams, pages: pages.map((p, i) => (i ? p : { ...p, items: [...added, ...p.items] })) }
    })
  }
  const listed = before.flatMap(([, d]) => (d as DocumentLists | undefined)?.pages?.flatMap((p) => p.items) ?? [])
  for (const id of ids) {
    const inList = listed.find((d) => d.id === id)?.status
    const detail = before.find(([key]) => key[1] === 'detail' && key[2] === id && key.length === 3)?.[1] as DocumentDetail | undefined
    const status = detail?.status ?? inList
    if (status) client.setQueryData<DocumentDetail>(keys.document(id), (d) => d && { ...d, status })
    if (inList === 'inbox') inbox++
  }
  client.setQueryData<Me>(keys.me(), (me) => me && { ...me, inboxCount: me.inboxCount + inbox })
}

/**
 * File, trash and restore for one or many documents: the lists change at once,
 * a toast offers undo, and a refusal by the server puts everything back.
 *
 * `file` cannot be undone on the server (it confirms tags), so it only offers undo
 * where the caller passes one.
 */
export function useDocumentActions() {
  const client = useQueryClient()
  const { t } = useTranslation('domain')

  const mutation = useMutation({
    mutationKey: STATUS,
    scope: inOrder,
    mutationFn: async ({ ids, action }: { ids: string[]; action: 'file' | 'trash' | 'restore'; onUndo?: () => void; silent?: boolean }) => {
      const [only] = ids
      if (ids.length > 1 || !only) return (await api.documents.bulk({ ids, action })).failed.length
      if (action === 'trash') await api.documents.remove(only)
      else await api.documents[action](only)
      return 0
    },
    onMutate: async ({ ids, action }) => {
      await client.cancelQueries({ queryKey: keys.documents() })
      return setStatus(client, ids, action === 'trash' ? 'trashed' : 'filed')
    },
    onSuccess: (failed, { ids, action, onUndo, silent }) => {
      if (failed) toast({ title: t('actions.failed', { count: failed }), tone: 'error' })
      const count = ids.length - failed
      if (action === 'file') flashFox('joy')
      if (silent || count < 1) return
      const title = t(action === 'file' ? 'actions.filed' : action === 'trash' ? 'actions.trashed' : 'actions.restored', { count })
      if (action === 'trash') toastUndo(title, onUndo ?? (() => mutation.mutate({ ids, action: 'restore', silent: true })))
      else if (onUndo) toastUndo(title, onUndo)
      else toast({ title, tone: 'success' })
    },
    onError: (err, { ids }, before) => {
      if (before) takeBack(client, ids, before)
      toastError(err)
    },
    onSettled: (_failed, _err, { ids }) => {
      ids.forEach((id) => stale.add(id))
      if (client.isMutating({ mutationKey: STATUS }) > 1) return
      void refreshDocuments(client, [...stale])
      stale.clear()
      void client.invalidateQueries({ queryKey: keys.me() })
    },
  })

  return {
    file: (ids: string | string[], onUndo?: () => void) => mutation.mutate({ ids: [ids].flat(), action: 'file', onUndo }),
    trash: (ids: string | string[], onUndo?: () => void) => mutation.mutate({ ids: [ids].flat(), action: 'trash', onUndo }),
    restore: (ids: string | string[]) => mutation.mutate({ ids: [ids].flat(), action: 'restore' }),
    busy: mutation.isPending,
  }
}
