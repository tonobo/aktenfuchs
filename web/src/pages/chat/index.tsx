import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { ArrowDownIcon, ChevronDownIcon, FileXIcon, HistoryIcon, SquarePenIcon, UsersIcon } from 'lucide-react'
import { Fragment, useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys, queries, type ChatDetail, type ChatMode, type Document } from '@/api'
import { useScope } from '@/app/scope'
import { useMe } from '@/app/session'
import { DocumentThumb, NoAiIcon, TenantLabel } from '@/components/document'
import { cn } from '@/lib/cn'
import { useMediaQuery } from '@/lib/store'
import { Fox } from '@/mascot'
import { Banner, Button, EmptyState, errorText, IconButton, Menu, MenuLabel, MenuRadio, Sheet, Skeleton, toastError, useDocumentTitle } from '@/ui'
import { ask, startChat, stopAnswer, useAnswer, useMessages } from './answers'
import { Actions } from './actions'
import { Composer } from './composer'
import { ChatMenu, History, Recent } from './history'
import { Failure, FinishedAnswer, LiveAnswer, Question } from './message'
import { ModeChoice } from './modes'
import { isPause, Paused, usePause } from './paused'

export function ChatPage() {
  const { t } = useTranslation('chat')
  const { chatId } = useParams({ strict: false })
  const { q, documentId } = useSearch({ strict: false })
  const side = useMediaQuery('(width >= 64rem)')
  return (
    <div className="mx-auto grid w-full max-w-[84rem] animate-fade px-4 md:px-8 lg:grid-cols-[16rem_minmax(0,1fr)] lg:gap-10">
      {side && (
        <aside className="sticky top-[var(--top-h)] flex h-[calc(100dvh-var(--top-h)-0.5rem)] flex-col gap-3 pt-2">
          <div className="flex min-h-14 items-center justify-between">
            <h1 className="text-2xl">{t('title')}</h1>
            <Link to="/chat" search={{}} aria-label={t('new')} title={t('new')} className="grid size-10 place-items-center rounded-md text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink"><SquarePenIcon className="size-5" /></Link>
          </div>
          <History current={chatId} />
        </aside>
      )}
      {chatId ? <SavedChat key={chatId} id={chatId} side={side} /> : <NewChat key={documentId ?? ''} q={q} documentId={documentId} side={side} />}
    </div>
  )
}

/** Fills the screen, so that the text field stands at its lower edge from the start. */
function Column({ children }: { children: ReactNode }) {
  return <section className="flex min-h-[calc(100dvh-var(--top-h)-var(--bar-h)-0.5rem)] min-w-0 flex-col lg:max-w-[50rem]">{children}</section>
}

/** Title of the conversation and, without a column for them, the way to the other chats. */
function Head({ title, side, heading = false, children }: { title: string; side: boolean; heading?: boolean; children?: ReactNode }) {
  const { t } = useTranslation('chat')
  const [open, setOpen] = useState(false)
  useDocumentTitle(title)
  const Title = side ? 'h2' : 'h1'
  return (
    <header className="flex min-h-14 items-center gap-1 pt-2 pb-2">
      <Title className={cn('min-w-0 flex-1 truncate', side || !heading ? 'text-lg' : 'text-2xl')}>{side && heading ? '' : title}</Title>
      {children}
      {!side && (
        <>
          <IconButton label={t('history')} onClick={() => setOpen(true)}><HistoryIcon /></IconButton>
          {!heading && <Link to="/chat" search={{}} aria-label={t('new')} className="grid size-11 place-items-center rounded-md text-ink-2 active:bg-press"><SquarePenIcon className="size-5" /></Link>}
          <Sheet open={open} onOpenChange={setOpen} title={t('history')}><History onPick={() => setOpen(false)} /></Sheet>
        </>
      )}
    </header>
  )
}

// ----- new -----

/** First questions being sent. Outside React: effects may run twice, and the question must not. */
const starting = new Set<string>()

function NewChat({ q, documentId, side }: { q?: string; documentId?: string; side: boolean }) {
  const { t } = useTranslation('chat')
  const client = useQueryClient()
  const navigate = useNavigate()
  const { features } = useMe()
  const sidebar = useScope() ?? null
  const [chosen, setChosen] = useState<string | null>()
  const scope = chosen === undefined ? sidebar : chosen
  // On purpose not remembered: every chat begins with reading.
  const [mode, setMode] = useState<ChatMode>('read')
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState<string>()
  const about = useQuery({ ...queries.document(documentId ?? ''), enabled: Boolean(documentId) })
  const noAi = about.data?.aiPolicy === 'none'
  const pause = usePause()
  const blocked = !features.ai || pause.loading || Boolean(pause.code) || noAi || about.isError

  const start = useCallback(async (question: string) => {
    const key = `${documentId ?? ''} ${question}`
    if (starting.has(key)) return
    starting.add(key)
    setBusy(true)
    setFailed(undefined)
    try {
      const chatId = await startChat(client, question, { tenantScope: scope, documentId, mode })
      await navigate({ to: '/chat/$chatId', params: { chatId }, search: {}, replace: true })
    } catch (err) {
      toastError(err)
      setFailed(question)
      void navigate({ to: '/chat', search: documentId ? { documentId } : {}, replace: true })
    } finally {
      starting.delete(key)
      setBusy(false)
    }
  }, [client, documentId, mode, navigate, scope])

  // Search and palette hand over a question in the address: it is asked right away.
  const handed = q !== undefined && !blocked && !(documentId && about.isPending)
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- shows that the question is on its way
    if (handed) void start(q)
  }, [handed, q, start])

  const suggestions = documentId ? (['about', 'todo', 'deadlines'] as const) : (['spend', 'warranty', 'cancel', 'due'] as const)
  return (
    <Column>
      <Head title={t('title')} side={side} heading />
      <div className="my-auto flex flex-col gap-7 py-4">
        <div className="flex flex-col items-center text-center">
          <Fox state={noAi ? 'confused' : busy ? 'search' : 'idle'} size={side ? 152 : 116} />
          <h2 className="mt-3 text-xl">{t(documentId ? 'helloDocument' : 'hello')}</h2>
          {!documentId && <p className="mt-1.5 max-w-md text-ink-2">{t('helloText')}</p>}
        </div>
        {documentId && <AboutDocument doc={about.data} gone={about.isError} className="mx-auto" />}
        {!features.ai && <Banner tone="warn" title={t('off')} action={<Button size="sm" asChild><Link to="/search" search={q ? { q } : {}}>{t('toSearch')}</Link></Button>}>{t('offText')}</Banner>}
        {pause.code && <Paused code={pause.code} action={<Button size="sm" asChild><Link to="/search" search={q ? { q } : {}}>{t('toSearch')}</Link></Button>} />}
        {noAi && <Banner icon={<NoAiIcon className="size-[1.125rem]" />} title={t('noAi')} action={<Button size="sm" asChild><Link to="/chat" search={{}}>{t('other')}</Link></Button>}>{t('noAiText')}</Banner>}
        {!blocked && (
          <ul aria-label={t('suggestions')} className="mx-auto grid w-full max-w-2xl gap-2 sm:grid-cols-2">
            {suggestions.map((k) => (
              <li key={k}>
                <button type="button" disabled={busy} onClick={() => void start(t(`suggest.${k}`))} className="flex min-h-13 w-full items-center rounded-md border border-line bg-card px-4 py-2.5 text-left text-sm font-medium transition-colors duration-150 hover:border-line-strong disabled:opacity-50">{t(`suggest.${k}`)}</button>
              </li>
            ))}
          </ul>
        )}
        {!documentId && <Recent />}
      </div>
      <Composer key={failed} above={features.ai && <div className="-ml-1 flex items-center gap-1"><ModeChoice value={mode} onChange={setMode} />{!documentId && <ScopeChoice value={scope} onChange={setChosen} className="min-w-0 max-md:min-h-11" />}</div>} id={`new-${documentId ?? ''}`} initial={failed ?? (blocked ? q : undefined)} running={busy} disabled={blocked} placeholder={t(documentId ? 'askDocument' : 'ask')} onSend={(text) => void start(text)} />
    </Column>
  )
}

/** Whose documents the fox may use for this chat. */
function ScopeChoice({ value, onChange, className }: { value: string | null; onChange: (tenantId: string | null) => void; className?: string }) {
  const { t } = useTranslation('chat')
  const owners = useMe().tenants.filter((x) => x.kind !== 'virtual')
  const current = owners.find((o) => o.id === value)
  if (owners.length < 2) return null
  return (
    <Menu
      align="start"
      trigger={
        <button type="button" className={cn('inline-flex min-h-10 max-w-full items-center gap-1.5 rounded-md px-2 text-sm font-medium text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink md:min-h-9', className)}>
          <span className="sr-only">{t('scope')}</span>
          {current ? <TenantLabel tenant={current} /> : <><UsersIcon aria-hidden className="size-4 shrink-0" /><span className="truncate">{t('scopeAll')}</span></>}
          <ChevronDownIcon aria-hidden className="size-4 shrink-0" />
        </button>
      }
    >
      <MenuLabel>{t('scope')}</MenuLabel>
      <MenuRadio value={current?.id ?? 'all'} onChange={(v) => onChange(v === 'all' ? null : v)} options={[{ value: 'all', label: t('scopeAll'), icon: <UsersIcon /> }, ...owners.map((o) => ({ value: o.id, label: <TenantLabel tenant={o} /> }))]} />
    </Menu>
  )
}

function AboutDocument({ doc, gone, className }: { doc?: Document; gone: boolean; className?: string }) {
  const { t } = useTranslation('chat')
  if (gone) return <p className={cn('flex items-center gap-2 text-sm text-ink-2', className)}><FileXIcon aria-hidden className="size-4" />{t('documentGone')}</p>
  if (!doc) return <Skeleton className={cn('h-14 w-64', className)} />
  return (
    <Link to="/documents/$documentId" params={{ documentId: doc.id }} className={cn('flex max-w-full items-center gap-3 rounded-md border border-line bg-card py-2 pr-4 pl-3 transition-colors duration-150 hover:border-line-strong', className)}>
      <DocumentThumb doc={doc} size="sm" className="w-7!" />
      <span className="min-w-0"><span className="block text-xs text-ink-2">{t('onlyThis')}</span><span className="block truncate text-sm font-semibold">{doc.title}</span></span>
    </Link>
  )
}

// ----- saved -----

function SavedChat({ id, side }: { id: string; side: boolean }) {
  const { t } = useTranslation('chat')
  const client = useQueryClient()
  const { features } = useMe()
  const { data: chat, error, isError, refetch } = useQuery(queries.chat(id))
  const answer = useAnswer(id)
  const messages = useMessages(chat)
  const about = useQuery({ ...queries.document(chat?.documentId ?? ''), enabled: Boolean(chat?.documentId) })
  const noAi = about.data?.aiPolicy === 'none'
  const gone = Boolean(chat?.documentId) && about.isError
  const { end, away, toEnd } = useFollow(Boolean(chat))
  const send = useCallback((text: string, again = false) => {
    void ask(client, id, text, again)
    toEnd()
  }, [client, id, toEnd])
  const scope = useMutation({
    mutationFn: (tenantScope: string | null) => api.chats.update(id, { tenantScope }),
    onMutate: (tenantScope) => {
      const before = client.getQueryData<ChatDetail>(keys.chat(id))?.tenantScope ?? null
      client.setQueryData<ChatDetail>(keys.chat(id), (c) => c && { ...c, tenantScope })
      return before
    },
    onError: (err, _scope, before = null) => {
      client.setQueryData<ChatDetail>(keys.chat(id), (c) => c && { ...c, tenantScope: before })
      toastError(err)
    },
    onSettled: () => client.invalidateQueries({ queryKey: keys.chat(id) }),
  })
  const mode = useMutation({
    mutationKey: ['chat-mode', id],
    // One after the other, so that the last choice is the one that counts.
    scope: { id: `chat-mode-${id}` },
    mutationFn: (mode: ChatMode) => api.chats.update(id, { mode }),
    onMutate: (mode) => {
      const before = client.getQueryData<ChatDetail>(keys.chat(id))?.mode
      client.setQueryData<ChatDetail>(keys.chat(id), (c) => c && { ...c, mode })
      return before
    },
    onError: (err, _mode, before) => {
      // The button must never promise less than Fips may really do.
      client.setQueryData<ChatDetail>(keys.chat(id), (c) => c && { ...c, mode: before ?? c.mode })
      toastError(err)
    },
    onSettled: () => {
      if (client.isMutating({ mutationKey: ['chat-mode', id] }) === 1) void client.invalidateQueries({ queryKey: keys.chat(id) })
    },
  })
  const pause = usePause()
  const running = Boolean(answer)
  const wasRunning = usePrevious(running)

  if (isError && !chat) {
    const missing = error instanceof ApiError && error.code === 'not_found'
    return (
      <Column>
        <Head title={t('title')} side={side} heading />
        <EmptyState art={<Fox state="confused" size={144} />} title={missing ? t('chatGone') : errorText(error)} action={missing ? <Button asChild variant="primary"><Link to="/chat" search={{}}>{t('new')}</Link></Button> : <Button onClick={() => void refetch()}>{t('retry')}</Button>} />
      </Column>
    )
  }
  const last = messages.at(-1)
  const lastQuestion = messages.findLast((m) => m.role === 'user')?.content
  const canAsk = features.ai && !pause.code && !noAi && !gone
  // The last answer may say it already.
  const paused = pause.code && !isPause(last?.error) ? pause.code : null
  const retry = canAsk && !running && lastQuestion ? () => send(lastQuestion, true) : undefined
  return (
    <Column>
      <Head title={chat ? chat.title || answer?.question || t('untitled') : t('loading')} side={side}>
        {chat && <ChatMenu chat={chat} current size="md" />}
      </Head>
      {chat && (chat.documentId ? <div className="pb-4"><AboutDocument doc={about.data} gone={gone} className="w-fit" /></div> : <div className="-ml-2 pb-2"><ScopeChoice value={chat.tenantScope} onChange={(v) => scope.mutate(v)} /></div>)}
      <div className="flex flex-col gap-6 pt-2 pb-6">
        {!chat && [1, 2, 3].map((n) => <Skeleton key={n} className={n % 2 ? 'ml-auto h-12 w-1/2' : 'h-32'} />)}
        {messages.map((m, i) => m.role === 'user' ? <Fragment key={i}><Question text={m.content} /><Actions chatId={id} actions={m.actions} /></Fragment> : <FinishedAnswer key={i} chatId={id} message={m} onRetry={i === messages.length - 1 ? retry : undefined} />)}
        {answer && <LiveAnswer chatId={id} answer={answer} />}
        {chat && !answer && last?.role === 'user' && <Failure code="unanswered" onRetry={retry} />}
      </div>
      <p role="status" className="sr-only">{running ? t('thinking') : wasRunning ? t(last?.error || last?.stopped ? 'endedBadly' : 'ready') : ''}</p>
      <div ref={end} />
      {!features.ai && <Banner tone="warn" className="mb-3" title={t('off')}>{t('offText')}</Banner>}
      {paused && <div className="mb-4"><Paused code={paused} /></div>}
      {noAi && <Banner className="mb-3" icon={<NoAiIcon className="size-[1.125rem]" />} title={t('noAi')}>{t('noAiText')}</Banner>}
      {away && (
        <div className="pointer-events-none sticky bottom-[calc(var(--bar-h)+10rem)] z-20 -mt-11 flex h-11 justify-center">
          <button type="button" onClick={toEnd} aria-label={t('toEnd')} className="pointer-events-auto grid size-11 animate-pop place-items-center rounded-full bg-card shadow-float"><ArrowDownIcon className="size-5" /></button>
        </div>
      )}
      <Composer id={id} above={chat && features.ai && <div className="-ml-1"><ModeChoice value={chat.mode} onChange={(v) => mode.mutate(v)} /></div>} running={running} disabled={!canAsk} placeholder={t(chat?.documentId ? 'askDocument' : 'askMore')} onSend={(text) => send(text)} onStop={() => stopAnswer(id)} />
    </Column>
  )
}

function usePrevious(value: boolean): boolean {
  const [seen, setSeen] = useState(value)
  if (value && !seen) setSeen(true)
  return seen
}

const NEAR = 140
const fromEnd = () => document.documentElement.scrollHeight - window.innerHeight - window.scrollY

/** Keeps the newest text in view, unless the reader has scrolled up. */
function useFollow(ready: boolean) {
  const end = useRef<HTMLDivElement>(null)
  const following = useRef(true)
  const [away, setAway] = useState(false)
  const toEnd = useCallback(() => {
    following.current = true
    // After the new question is drawn. The scroll event then hides the button.
    requestAnimationFrame(() => window.scrollTo({ top: document.documentElement.scrollHeight }))
  }, [])
  useLayoutEffect(() => {
    if (ready) toEnd()
  }, [ready, toEnd])
  useEffect(() => {
    const look = () => setAway(fromEnd() > window.innerHeight * 0.6)
    const onScroll = () => {
      following.current = fromEnd() < NEAR
      look()
    }
    window.addEventListener('scroll', onScroll, { passive: true })
    const grown = new ResizeObserver(() => {
      if (following.current) window.scrollTo({ top: document.documentElement.scrollHeight })
      look()
    })
    const column = end.current?.parentElement
    if (column) grown.observe(column)
    return () => {
      window.removeEventListener('scroll', onScroll)
      grown.disconnect()
    }
  }, [])
  return { end, away, toEnd }
}
