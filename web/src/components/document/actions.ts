import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys, queries, type Category, type Document, type DocumentDetail, type DocumentPatch, type FactInput, type List, type Share, type Tag } from '@/api'
import { patchDocument as change } from '@/app/documents'
import { useDocumentActions } from '@/app/document-actions'
import { useMe } from '@/app/session'
import { inOrder } from '@/app/writes'
import { errorText, toast, toastError, toastUndo } from '@/ui'
import { applyPatch, editingTenant, mergeFacts, shownOf, toInput } from './values'

const scope = inOrder
const EDIT = ['document-edit']

const cached = <T,>(client: QueryClient, key: 'tags' | 'categories') => client.getQueriesData<List<T>>({ queryKey: [key] }).flatMap(([, l]) => l?.items ?? [])

function useStore() {
  const client = useQueryClient()
  return {
    client,
    /** Takes over the server's answer, unless a later edit is still on its way. */
    accept: (doc: DocumentDetail) => {
      if (client.isMutating({ mutationKey: [...EDIT, doc.id] }) > 1) return
      client.setQueryData(keys.document(doc.id), doc)
      change(client, doc.id, (d) => ({ ...d, ...Object.fromEntries(Object.entries(doc).filter(([k]) => k in d)) }))
    },
    refresh: (...more: (readonly string[])[]) => {
      for (const queryKey of [keys.documentLists(), ...more]) void client.invalidateQueries({ queryKey })
    },
  }
}

/** Text for an edit that did not arrive. Without a connection the reason alone would not say what is lost. */
const useNotSaved = () => {
  const { t } = useTranslation('document')
  return (err: unknown, again?: () => void) =>
    toast({ title: t('notSaved', { reason: errorText(err) }), tone: 'error', duration: 10_000, error: err, ...(again ? { action: { label: t('again'), onClick: again } } : {}) })
}

/** What an edit changed, so that a refusal takes back exactly this, also without a connection. */
type Undo = { before: Document; after: Document }
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
function takeBack(client: QueryClient, { before, after }: Undo) {
  change(client, before.id, (d) => {
    const old = Object.entries(before).filter(([k, v]) => {
      const key = k as keyof Document
      // A later edit of the same value stays.
      return key in d && !same(v, after[key]) && same(d[key], after[key])
    })
    return { ...d, ...Object.fromEntries(old) }
  })
}
const inCache = (client: QueryClient, doc: Document): Document => client.getQueryData<DocumentDetail>(keys.document(doc.id)) ?? doc

/**
 * Saves title, date, sender, category and tags at once; a refusal puts the old values back.
 * `was` is what the page showed when somebody began to type, if that is not what it shows now.
 */
export function useEditDocument(doc: Document) {
  const { client, accept, refresh } = useStore()
  const notSaved = useNotSaved()
  const { mutate } = useMutation({
    mutationKey: [...EDIT, doc.id],
    scope,
    mutationFn: (patch: DocumentPatch) => api.documents.update(doc.id, patch),
    onMutate: async (patch) => {
      await client.cancelQueries({ queryKey: keys.documents() })
      const apply = <D extends Document>(d: D) => applyPatch(d, patch, { tags: cached<Tag>(client, 'tags'), categories: cached<Category>(client, 'categories') })
      const before = inCache(client, doc)
      change(client, doc.id, apply)
      return { before, after: apply(before) }
    },
    onSuccess: (next, patch) => {
      accept(next)
      if (patch.correspondentName) void client.invalidateQueries({ queryKey: keys.correspondents() })
    },
    onError: (err, patch, undo) => {
      if (undo) takeBack(client, undo)
      // Whoever has read the message and presses this wants their own value.
      notSaved(err, () => mutate({ ...patch, was: undefined }))
      refresh(keys.document(doc.id))
    },
  })
  return (patch: DocumentPatch, options?: { onError?: () => void }, was?: DocumentPatch['was']) => mutate({ ...patch, was: { ...shownOf(doc, patch), ...was } }, options)
}

/** Facts as they shall be, and as the page showed them before. */
export type FactsChange = { facts: FactInput[]; was: FactInput[] }

export function useSetFacts(doc: Document) {
  const { client, accept, refresh } = useStore()
  const notSaved = useNotSaved()
  const { mutate } = useMutation({
    mutationKey: [...EDIT, doc.id],
    scope,
    mutationFn: ({ facts, was }: FactsChange) => api.documents.setFacts(doc.id, facts.map(toInput), was.map(toInput)),
    onMutate: async ({ facts, was }) => {
      await client.cancelQueries({ queryKey: keys.documents() })
      const apply = <D extends Document>(d: D): D => ({ ...d, facts: mergeFacts(d.facts, facts, was) })
      const before = inCache(client, doc)
      change(client, doc.id, apply)
      return { before, after: apply(before) }
    },
    onSuccess: accept,
    onError: (err, change, undo) => {
      if (undo) takeBack(client, undo)
      // Against somebody else's value the same again would be refused again: the field stays open for a decision.
      notSaved(err, err instanceof ApiError && err.code === 'conflict' ? undefined : () => mutate(change))
      refresh(keys.document(doc.id))
    },
    onSettled: () => void client.invalidateQueries({ queryKey: keys.deadlines() }),
  })
  return mutate
}

/** "Passt", with a real undo: tags confirmed by it become suggestions again. */
export function useFiling() {
  const client = useQueryClient()
  const { file } = useDocumentActions()
  const unfile = useMutation({
    scope,
    mutationFn: api.documents.unfile,
    onSuccess: (doc) => client.setQueryData(keys.document(doc.id), doc),
    onError: toastError,
    onSettled: () => Promise.all([client.invalidateQueries({ queryKey: keys.documents() }), client.invalidateQueries({ queryKey: keys.me() })]),
  })
  return (id: string, onUndo?: () => void) =>
    file(id, () => {
      onUndo?.()
      unfile.mutate(id)
    })
}

export type ShareTarget = { targetTenantId: string; targetName: string; permission: Share['permission'] }

/** Sharing and ending a share act at once, and each is the undo of the other. */
export function useSharing(doc: Pick<Document, 'id'>) {
  const { t } = useTranslation('document')
  const { client, refresh } = useStore()
  const settle = () => refresh(keys.document(doc.id), keys.shares(), keys.tips())
  const add = useMutation({
    scope,
    mutationFn: (s: ShareTarget & { silent?: boolean }) => api.shares.create({ subject: 'document', subjectId: doc.id, targetTenantId: s.targetTenantId, permission: s.permission }),
    onSuccess: (share, s) => {
      change(client, doc.id, (d) => ({
        ...d,
        access: { ...d.access, sharedVia: [...d.access.sharedVia, { shareId: share.id, targetTenantId: s.targetTenantId, targetName: s.targetName }] },
        ...('shares' in d ? { shares: [...(d as unknown as DocumentDetail).shares, share] } : {}),
        ...('suggestions' in d ? { suggestions: (d as unknown as DocumentDetail).suggestions.filter((x) => !(x.kind === 'share' && x.tenantId === s.targetTenantId)) } : {}),
      }))
      if (!s.silent) toastUndo(t('share.done', { name: s.targetName }), () => remove.mutate({ share, silent: true }))
    },
    onError: toastError,
    onSettled: settle,
  })
  const remove = useMutation({
    scope,
    mutationFn: ({ share }: { share: Share; silent?: boolean }) => api.shares.remove(share.id),
    onSuccess: (_, { share, silent }) => {
      change(client, doc.id, (d) => ({
        ...d,
        access: { ...d.access, sharedVia: d.access.sharedVia.filter((x) => x.shareId !== share.id) },
        ...('shares' in d ? { shares: (d as unknown as DocumentDetail).shares.filter((x) => x.id !== share.id) } : {}),
      }))
      if (!silent) toastUndo(t('share.ended', { name: share.targetName }), () => add.mutate({ ...share, silent: true }))
    },
    onError: toastError,
    onSettled: settle,
  })
  const permit = useMutation({
    scope,
    mutationFn: ({ share, permission }: { share: Share; permission: Share['permission'] }) => api.shares.update(share.id, { permission }),
    onSuccess: (_, { share, permission }) =>
      change(client, doc.id, (d) => ({
        ...d,
        ...('shares' in d ? { shares: (d as unknown as DocumentDetail).shares.map((x) => (x.id === share.id ? { ...x, permission } : x)) } : {}),
      })),
    onError: toastError,
    onSettled: settle,
  })
  return {
    share: add.mutate,
    unshare: (share: Share) => remove.mutate({ share }),
    permit: (share: Share, permission: Share['permission']) => permit.mutate({ share, permission }),
    busy: add.isPending || remove.isPending || permit.isPending,
  }
}

/** A new owner: moved at once where the user may edit, offered everywhere else. */
export function useGiveAway(doc: DocumentDetail) {
  const { t } = useTranslation('document')
  const { client, refresh } = useStore()
  const settle = () => {
    refresh(keys.document(doc.id), keys.handovers(), keys.shares(), keys.tips())
    void client.invalidateQueries({ queryKey: keys.me() })
  }
  const move = useMutation({
    scope,
    mutationFn: async (to: { id: string; name: string; withMail?: boolean; back?: Document['aiPolicy'] }) => {
      const next = await api.documents.move(doc.id, to.id, to.withMail)
      // An archive without AI has changed this, too.
      return to.back && next.aiPolicy !== to.back ? api.documents.update(doc.id, { aiPolicy: to.back }) : next
    },
    onMutate: () => ({ from: { id: doc.tenantId, name: doc.tenantName, withMail: true, back: doc.aiPolicy }, shared: doc.access.sharedVia.length > 0 }),
    onSuccess: (next, to, { from, shared }) => {
      client.setQueryData(keys.document(doc.id), next)
      const title = t('give.moved', { name: to.name })
      if (to.back) return
      // Shares end with a move, so only a document without any can go back to exactly what it was.
      if (!shared) toastUndo(title, () => move.mutate(from))
      else toast({ title, tone: 'success' })
    },
    onError: toastError,
    onSettled: settle,
  })
  const withdraw = useMutation({ scope, mutationFn: api.handovers.withdraw, onError: toastError, onSettled: settle })
  const offer = useMutation({
    scope,
    mutationFn: (to: { id: string; name: string; withMail?: boolean }) => api.documents.handover(doc.id, to.id, to.withMail),
    onSuccess: (h, to) => toastUndo(t('give.offered', { name: to.name }), () => withdraw.mutate(h.id)),
    onError: toastError,
    onSettled: settle,
  })
  return { move: move.mutate, offer: offer.mutate, withdraw: withdraw.mutate, busy: move.isPending || offer.isPending }
}

export function useReprocess(id: string) {
  const { t } = useTranslation('document')
  const { client, refresh } = useStore()
  return useMutation({
    scope,
    mutationFn: () => api.documents.reprocess(id),
    onSuccess: (doc) => {
      client.setQueryData(keys.document(id), doc)
      toast({ title: t('reprocessing'), tone: 'success' })
    },
    onError: toastError,
    onSettled: () => refresh(keys.document(id)),
  })
}

/** Tags, categories and senders that fit an edit of this document. */
export function useVocabulary(doc: Pick<Document, 'tenantId' | 'access'>) {
  const me = useMe()
  const tenant = editingTenant(doc, me)
  const tags = useQuery(queries.tags(tenant))
  const categories = useQuery(queries.categories(tenant))
  // The owner's list of senders is never shown to people the document is shared with.
  const senders = useQuery({ ...queries.correspondents(tenant), enabled: doc.access.owner })
  return { tenant, tags: tags.data?.items ?? [], categories: categories.data?.items ?? [], senders: senders.data?.items ?? [] }
}

/** A wrong password is not a toast: the form says it next to the field. */
export function useUnlock(id: string) {
  const { t } = useTranslation('document')
  const { client, refresh } = useStore()
  return useMutation({
    scope,
    mutationFn: (body: { password: string; remember: boolean }) => api.documents.unlock(id, body),
    onSuccess: ({ document, others }) => {
      client.setQueryData(keys.document(id), document)
      void client.invalidateQueries({ queryKey: keys.pdfPasswords() })
      toast({ title: others > 0 ? t('failure.unlockedOthers', { count: others }) : t('failure.unlocked'), tone: 'success' })
    },
    onError: (err) => {
      if (!(err instanceof ApiError && err.fields.password)) toastError(err)
    },
    onSettled: () => refresh(keys.document(id)),
  })
}
