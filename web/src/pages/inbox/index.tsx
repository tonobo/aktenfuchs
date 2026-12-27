import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { infinite, queries, type Document } from '@/api'
import { useDocumentActions } from '@/app/document-actions'
import { useScope } from '@/app/scope'
import { useMe } from '@/app/session'
import { DocumentThumb } from '@/components/document'
import { useFiling } from '@/components/document/actions'
import { isUnreadable } from '@/components/document/notices'
import { useHotkeys } from '@/lib/hotkeys'
import { useIsWide, useMediaQuery } from '@/lib/store'
import { Fox } from '@/mascot'
import { Banner, Button, EmptyState, errorText, Kbd, Page, Skeleton } from '@/ui'
import { InboxCard, ProcessingRow } from './card'
import { IncomingHandovers, OutgoingHandovers, useHandovers } from './handovers'

export function InboxPage() {
  const { t } = useTranslation('inbox')
  const tenant = useScope()
  const client = useQueryClient()
  const navigate = useNavigate()
  const wide = useIsWide()
  // Room for the first page next to the card: checking an amount needs no click.
  const preview = useMediaQuery('(width >= 78rem)')
  const list = useInfiniteQuery(infinite.documents({ status: 'inbox', sort: 'added', tenant }))
  const all = list.data?.pages.flatMap((p) => p.items) ?? []
  // Documents that others share while they are still in their inbox are for them to decide.
  const mine = all.filter((d) => d.access.owner && d.access.canEdit)
  const reading = mine.filter((d) => d.status === 'processing' && !d.processing?.error)
  const docs = mine.filter((d) => !reading.includes(d))
  const { incoming, outgoing } = useHandovers()
  const loose = useQuery(queries.stacks()).data?.open.filter((s) => s.verdict !== 'no' && (!tenant || s.tenantId === tenant)).length ?? 0

  const [chosen, setChosen] = useState<string | null>(null)
  const [moved, setMoved] = useState(false)
  const [done, setDone] = useState(0)
  const file = useFiling()
  const { trash } = useDocumentActions()

  const index = Math.max(0, docs.findIndex((d) => d.id === chosen))
  const active: Document | undefined = docs[index]
  const following = docs[index + 1]

  // The next card opens with everything in it.
  useEffect(() => {
    if (following) void client.prefetchQuery(queries.document(following.id))
  }, [client, following])

  const open = (d: Document | undefined) => {
    if (!d) return
    setChosen(d.id)
    setMoved(true)
  }
  /** Removes a document from view and opens the one that takes its place. */
  const leave = (d: Document, act: (undo: () => void) => void) => {
    const at = docs.indexOf(d)
    if (d === active) open(docs[at + 1] ?? docs[at - 1])
    setDone((n) => n + 1)
    act(() => {
      setDone((n) => n - 1)
      open(d)
    })
  }
  const fileIt = (d: Document) => leave(d, (undo) => file(d.id, undo))
  const trashIt = (d: Document) => {
    // The shell's undo already restores it, so only the view needs no extra step.
    if (d === active) open(docs[docs.indexOf(d) + 1] ?? docs[docs.indexOf(d) - 1])
    trash(d.id)
  }

  useHotkeys({
    j: () => open(docs[index + 1]),
    k: () => open(docs[index - 1]),
    Enter: () => active && !isUnreadable(active) && fileIt(active),
    e: () => {
      const title = document.querySelector<HTMLTextAreaElement>('[aria-current="true"] [data-field="title"]')
      title?.focus()
      title?.select()
    },
    o: () => active && void navigate({ to: '/documents/$documentId', params: { documentId: active.id } }),
    x: () => active && trashIt(active),
  }, docs.length > 0)

  const empty = list.isSuccess && docs.length === 0
  return (
    <Page title={t('title')} meta={docs.length > 0 && t('waiting', { count: list.hasNextPage ? Math.max(docs.length, (list.data?.pages[0]?.total ?? 0) - reading.length) : docs.length })}>
      <div className={preview && active ? 'grid grid-cols-[minmax(0,44rem)_minmax(0,1fr)] gap-10' : 'max-w-[44rem]'}>
        <div className="min-w-0">
          <IncomingHandovers items={incoming} />
          {loose > 0 && <Banner tone="info" className="mb-4" action={<Button size="sm" asChild><Link to="/tidy">{t('tidyOpen')}</Link></Button>}>{t('tidy', { count: loose })}</Banner>}
          {list.isPending && <div className="flex flex-col gap-3"><Skeleton className="h-96 rounded-md" /><Skeleton className="h-28 rounded-md" /><Skeleton className="h-28 rounded-md" /></div>}
          {list.isError && <Banner tone="danger" action={<Button size="sm" onClick={() => void list.refetch()}>{t('retry')}</Button>}>{errorText(list.error)}</Banner>}
          {reading.length > 0 && (
            <section aria-label={t('reading')} className={docs.length ? 'mb-4' : undefined}>
              <ul className="divide-y divide-line">{reading.map((d) => <ProcessingRow key={d.id} doc={d} />)}</ul>
            </section>
          )}
          {docs.length > 0 && (
            <ul className="flex flex-col gap-3">
              {docs.map((d) => (
                <InboxCard
                  key={d.id}
                  doc={d}
                  active={d === active}
                  scroll={moved}
                  preview={preview}
                  onOpen={() => open(d)}
                  onFile={() => fileIt(d)}
                  onTrash={() => trashIt(d)}
                  onNext={following && (() => open(following))}
                />
              ))}
            </ul>
          )}
          {list.hasNextPage && <div className="mt-4 flex justify-center"><Button busy={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>{t('loadMore')}</Button></div>}
          {wide && docs.length > 0 && <KeyHints />}
          {empty && <Done count={done} reading={reading.length > 0} />}
          <OutgoingHandovers items={outgoing} />
        </div>
        {preview && active && <Preview doc={active} />}
      </div>
    </Page>
  )
}

function Preview({ doc }: { doc: Document }) {
  const { t } = useTranslation('inbox')
  return (
    <aside aria-label={t('preview')} className="sticky top-[calc(var(--top-h)+0.75rem)] max-w-md self-start">
      <Link to="/documents/$documentId" params={{ documentId: doc.id }} title={t('openDocument')} className="block rounded-sm">
        <DocumentThumb key={doc.id} doc={doc} size="fill" className="animate-fade" />
      </Link>
      {doc.pageCount > 1 && <p className="num mt-3 text-center text-sm text-ink-2">{t('firstOf', { count: doc.pageCount })}</p>}
    </aside>
  )
}

function KeyHints() {
  const { t } = useTranslation('inbox')
  const keys: [string[], string][] = [[['J', 'K'], t('keys.move')], [['Enter'], t('confirm')], [['E'], t('keys.edit')], [['O'], t('keys.open')], [['X'], t('trash')]]
  return (
    <ul className="mt-6 flex flex-wrap gap-x-5 gap-y-2 text-xs text-ink-2 pointer-coarse:hidden">
      {keys.map(([k, label]) => <li key={label} className="flex items-center gap-1.5">{k.map((x) => <Kbd key={x}>{x}</Kbd>)}{label}</li>)}
    </ul>
  )
}

/** The reward for an empty inbox: the fox is happy first, and then lies down. */
function Done({ count, reading }: { count: number; reading: boolean }) {
  const { t } = useTranslation('inbox')
  const { user } = useMe()
  const [asleep, setAsleep] = useState(count === 0)
  useEffect(() => {
    if (asleep) return
    const timer = setTimeout(() => setAsleep(true), 6000)
    return () => clearTimeout(timer)
  }, [asleep])
  return (
    <EmptyState
      art={user.mascot === 'off' ? undefined : <Fox state={reading ? 'read' : asleep ? 'sleep' : 'joy'} size={176} />}
      title={reading ? t('empty.reading') : t('empty.title')}
      action={!reading && <><Button asChild><Link to="/upload">{t('empty.upload')}</Link></Button><Button asChild><Link to="/camera">{t('empty.scan')}</Link></Button></>}
    >
      {reading ? t('empty.readingText') : count > 0 ? t('empty.count', { count }) : t('empty.text')}
    </EmptyState>
  )
}
