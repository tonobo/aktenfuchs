import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type JoinedStack, type StackPart, type StackProposal } from '@/api'
import { useScope } from '@/app/scope'
import { useWritableTenants } from '@/app/session'
import { DocumentThumb, TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { MergeDialog } from '@/pages/document/merge-dialog'
import { Banner, Button, Card, EmptyState, errorText, Page, Section, Skeleton, toast, toastError, toastUndo } from '@/ui'

export function TidyPage() {
  const { t } = useTranslation('tidy')
  const scope = useScope()
  const list = useQuery(queries.stacks())
  const mine = <T extends { tenantId: string }>(all: T[] = []) => all.filter((s) => !scope || s.tenantId === scope)
  const open = mine(list.data?.open)
  const joined = mine(list.data?.joined)
  return (
    <Page title={t('title')}>
      <div className="flex max-w-[52rem] flex-col gap-8">
        {list.isPending && <Skeleton className="h-64 rounded-md" />}
        {list.isError && <Banner tone="danger" action={<Button size="sm" onClick={() => void list.refetch()}>{t('retry')}</Button>}>{errorText(list.error)}</Banner>}
        {list.isSuccess && !open.length && !joined.length && <EmptyState title={t('none')}>{t('noneText')}</EmptyState>}
        {joined.length > 0 && (
          <Section title={t('joined.title')}>
            <p className="mb-2 text-sm text-ink-2">{t('joined.text')}</p>
            <ul className="divide-y divide-line">{joined.map((j) => <Joined key={j.id} stack={j} />)}</ul>
          </Section>
        )}
        {open.length > 0 && (
          <Section title={t('open.title')}>
            <p className="mb-3 text-sm text-ink-2">{t('open.text')}</p>
            <JoinAll stacks={open.filter((s) => s.verdict === 'yes' && !s.mixed)} />
            <ul className="flex flex-col gap-3">{open.map((s) => <li key={s.id}><Proposal stack={s} /></li>)}</ul>
          </Section>
        )}
      </div>
    </Page>
  )
}

function useRefresh() {
  const client = useQueryClient()
  return () => {
    for (const queryKey of [keys.stacks(), keys.documents(), keys.tips(), keys.me()]) void client.invalidateQueries({ queryKey })
  }
}

function Sheet({ part, tenantId, size }: { part: StackPart; tenantId: string; size: 'sm' | 'lg' }) {
  return <DocumentThumb size={size} doc={{ ...part, tenantId, status: 'filed', hasEInvoice: false }} />
}

/** Whose documents these are, if there can be a doubt. */
function Owner({ id }: { id: string }) {
  const tenants = useWritableTenants()
  const owner = tenants.find((x) => x.id === id)
  return owner && tenants.length > 1 ? <span className="text-sm text-ink-2"><TenantLabel tenant={owner} /></span> : null
}

function Joined({ stack }: { stack: JoinedStack }) {
  const { t } = useTranslation('tidy')
  const format = useFormat()
  const refresh = useRefresh()
  const doc = stack.document
  const apart = useMutation({
    mutationFn: () => api.documents.apart(doc.id),
    onSuccess: () => void toast({ title: t('joined.done') }),
    onError: toastError,
    onSettled: refresh,
  })
  return (
    <li className="flex items-center gap-4 py-3">
      <Sheet part={doc} tenantId={stack.tenantId} size="sm" />
      <div className="min-w-0 flex-1">
        <Link to="/documents/$documentId" params={{ documentId: doc.id }} className="block truncate font-semibold hover:underline">{doc.title}</Link>
        <p className="text-sm text-ink-2">{t('joined.from', { count: stack.parts })} · {format.ago(stack.at)}</p>
        <Owner id={stack.tenantId} />
      </div>
      <Button size="sm" aria-label={t('joined.apartNamed', { title: doc.title })} busy={apart.isPending} onClick={() => apart.mutate()}>{t('joined.apart')}</Button>
    </li>
  )
}

/** Does the same for several, one after the other, and goes on if one fails. */
async function each<T>(list: T[], act: (item: T) => Promise<unknown>) {
  const done: T[] = []
  let error: unknown
  for (const item of list) {
    try {
      await act(item)
      done.push(item)
    } catch (err) {
      error = err
    }
  }
  if (!done.length) throw error
  return { done, failed: list.length - done.length }
}

/** Joins what the small model takes for clear, and can undo that as a whole. */
function JoinAll({ stacks }: { stacks: StackProposal[] }) {
  const { t } = useTranslation('tidy')
  const refresh = useRefresh()
  const undo = useMutation({
    mutationFn: (list: StackProposal[]) => each(list, (s) => api.stacks.undo(s.id)),
    onSuccess: ({ failed }) => failed > 0 && toast({ title: t('open.undoFailed', { count: failed }), tone: 'error' }),
    onError: toastError,
    onSettled: refresh,
  })
  const all = useMutation({
    mutationFn: () => each(stacks, (s) => api.stacks.join(s.id, s.documents.map((d) => d.id))),
    onSuccess: ({ done, failed }) => {
      const title = t('open.allDone', { count: done.length })
      toastUndo(failed ? `${title}. ${t('open.allFailed', { count: failed })}` : title, () => undo.mutate(done))
    },
    onError: toastError,
    onSettled: refresh,
  })
  if (stacks.length < 2 && !all.isPending) return null
  return <Button className="mb-3" busy={all.isPending} onClick={() => all.mutate()}>{t('open.all', { count: stacks.length })}</Button>
}

function Proposal({ stack }: { stack: StackProposal }) {
  const { t } = useTranslation('tidy')
  const refresh = useRefresh()
  const [changing, setChanging] = useState(false)
  const join = useMutation({
    mutationFn: () => api.stacks.join(stack.id, stack.documents.map((d) => d.id)),
    onSuccess: () => void toast({ title: t('open.joined'), tone: 'success' }),
    onError: toastError,
    onSettled: refresh,
  })
  const refuse = useMutation({
    mutationFn: () => api.stacks.refuse(stack.id),
    onSuccess: () => void toast({ title: t('open.refused') }),
    onError: toastError,
    onSettled: refresh,
  })
  const busy = join.isPending || refuse.isPending
  return (
    <Card className="p-4">
      <Owner id={stack.tenantId} />
      <ol className="flex gap-4 overflow-x-auto pt-1 pb-3 pl-1" aria-label={t('open.count', { count: stack.documents.length })}>
        {stack.documents.map((d, i) => (
          <li key={d.id} className="w-24 shrink-0">
            <Link to="/documents/$documentId" params={{ documentId: d.id }} className="block hover:underline">
              <Sheet part={d} tenantId={stack.tenantId} size="lg" />
              <span className="mt-2 line-clamp-2 text-sm break-words"><span className="num text-ink-2">{i + 1}.</span> {d.title}</span>
            </Link>
          </li>
        ))}
      </ol>
      {(stack.verdict === 'yes' || stack.verdict === 'no') && <p className="mb-1 text-sm font-semibold">{t(`open.verdict.${stack.verdict}`)}</p>}
      {stack.mixed && <p className="mb-3 text-sm text-ink-2">{t('open.mixed')}</p>}
      {stack.missing.length > 0 && <p className="mb-3 text-sm text-ink-2">{t('open.missing', { count: stack.missing.length, pages: stack.missing.join(', ') })}</p>}
      <div className="flex flex-wrap gap-2">
        <Button variant="primary" busy={join.isPending} disabled={busy} onClick={() => join.mutate()}>{t('open.join')}</Button>
        <Button disabled={busy} onClick={() => setChanging(true)}>{t('open.change')}</Button>
        <Button variant="quiet" busy={refuse.isPending} disabled={busy} onClick={() => refuse.mutate()}>{t('open.refuse')}</Button>
      </div>
      {changing && <MergeDialog docs={stack.documents} open onOpenChange={setChanging} onDone={refresh} join={(ids) => api.stacks.join(stack.id, ids)} />}
    </Card>
  )
}
