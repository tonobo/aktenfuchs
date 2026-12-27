import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { EllipsisIcon, PencilIcon, SearchIcon, Trash2Icon } from 'lucide-react'
import { useDeferredValue, useEffect, useRef, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Chat, type ChatDetail, type List } from '@/api'
import { groupBy } from '@/lib/group'
import { cn } from '@/lib/cn'
import { localDay, useFormat } from '@/lib/format'
import { Banner, Button, ConfirmDialog, Dialog, errorText, Field, IconButton, Input, Menu, MenuItem, Skeleton, Spinner, toastError } from '@/ui'
import { stopAnswer, useRunning } from './answers'

/** All saved chats, newest first, with a search through titles and messages. */
export function History({ current, onPick }: { current?: string; onPick?: () => void }) {
  const { t } = useTranslation('chat')
  const [q, setQ] = useState('')
  const wanted = useDeferredValue(q.trim())
  const chats = useQuery({ ...queries.chats(wanted), placeholderData: keepPreviousData })
  const running = useRunning()
  const items = chats.data?.items ?? []
  const groups = [...groupBy(items, (c) => ageOf(c.updatedAt))]
  return (
    <div className="flex min-h-0 flex-col gap-3">
      {(items.length > 0 || q) && (
        <div className="relative shrink-0">
          <SearchIcon aria-hidden className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-ink-3" />
          <Input type="search" value={q} onChange={(e) => setQ(e.target.value)} aria-label={t('searchChats')} placeholder={t('searchChats')} className="pl-9" />
        </div>
      )}
      <nav aria-label={t('history')} className="-mx-1 min-h-0 flex-1 overflow-y-auto overscroll-contain px-1 pb-4">
        {chats.isPending && <div className="flex flex-col gap-2">{[1, 2, 3, 4].map((n) => <Skeleton key={n} className="h-11" />)}</div>}
        {chats.isError && items.length === 0 && <Banner tone="danger" action={<Button size="sm" onClick={() => void chats.refetch()}>{t('retry')}</Button>}>{errorText(chats.error)}</Banner>}
        {chats.isSuccess && items.length === 0 && <p className="py-3 text-sm text-ink-2">{t(q ? 'noChatsFound' : 'noChats')}</p>}
        {groups.map(([age, list]) => (
          <section key={age} className="mb-4">
            <h2 className="mb-1 px-3 text-xs font-medium tracking-normal text-ink-2">{t(`age.${age}`)}</h2>
            <ul>
              {list.map((c) => (
                <li key={c.id} className={cn('group/chat relative flex items-center rounded-sm transition-colors duration-150', c.id === current ? 'bg-press' : 'hover:bg-hover')}>
                  <Link to="/chat/$chatId" params={{ chatId: c.id }} search={{}} onClick={onPick} aria-current={c.id === current ? 'page' : undefined} className="flex min-h-12 min-w-0 flex-1 items-center gap-2 rounded-sm py-1.5 pr-1 pl-3 text-sm focus-visible:-outline-offset-2 md:min-h-10">
                    <span className={cn('truncate', c.id === current ? 'font-semibold' : 'font-medium')}>{c.title || t('untitled')}</span>
                    {running.has(c.id) && <Spinner className="ml-auto size-4 text-fox-text" />}
                  </Link>
                  <ChatMenu chat={c} current={c.id === current} className="mr-1 lg:opacity-0 lg:group-hover/chat:opacity-100 lg:focus-visible:opacity-100 lg:data-[state=open]:opacity-100" />
                </li>
              ))}
            </ul>
          </section>
        ))}
      </nav>
    </div>
  )
}

function ageOf(instant: string): 'today' | 'week' | 'older' {
  const day = localDay(0, new Date(instant))
  return day >= localDay() ? 'today' : day > localDay(-7) ? 'week' : 'older'
}

/** Three chats to go on with, where the list itself has no room. */
export function Recent() {
  const { t } = useTranslation('chat')
  const format = useFormat()
  const { data } = useQuery(queries.chats(''))
  if (!data?.items.length) return null
  return (
    <section className="lg:hidden">
      <h2 className="mb-1 text-sm">{t('recent')}</h2>
      <ul className="divide-y divide-line">
        {data.items.slice(0, 3).map((c) => (
          <li key={c.id}>
            <Link to="/chat/$chatId" params={{ chatId: c.id }} search={{}} className="flex min-h-12 items-center gap-3 text-sm">
              <span className="min-w-0 flex-1 truncate font-medium">{c.title || t('untitled')}</span>
              <span className="shrink-0 text-xs text-ink-2">{format.ago(c.updatedAt)}</span>
            </Link>
          </li>
        ))}
      </ul>
    </section>
  )
}

export function ChatMenu({ chat, current, className, size = 'sm' }: { chat: Chat; current: boolean; className?: string; size?: 'sm' | 'md' }) {
  const { t } = useTranslation('chat')
  const client = useQueryClient()
  const navigate = useNavigate()
  const [open, setOpen] = useState<'rename' | 'delete' | null>(null)
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (open !== 'rename') return
    // The closing menu holds the focus a moment longer.
    const timer = setTimeout(() => input.current?.focus(), 50)
    return () => clearTimeout(timer)
  }, [open])
  const trigger = useRef<HTMLButtonElement>(null)
  const close = () => {
    setOpen(null)
    // The menu item that opened the dialog is gone, so the focus would be lost.
    setTimeout(() => trigger.current?.focus({ preventScroll: true }))
  }
  const lists = { queryKey: [...keys.chats(), 'list'] }
  const [refused, setRefused] = useState<string>()
  const setTitle = (title: string) => {
    client.setQueriesData<List<Chat>>(lists, (l) => l && { ...l, items: l.items.map((c) => (c.id === chat.id ? { ...c, title } : c)) })
    client.setQueryData<ChatDetail>(keys.chat(chat.id), (c) => c && { ...c, title })
  }

  const rename = useMutation({
    mutationFn: (title: string) => api.chats.update(chat.id, { title }),
    onMutate: (title) => {
      close()
      setTitle(title)
      return chat.title
    },
    onError: (err, title, before = '') => {
      setTitle(before)
      // The new name is not lost: the dialog opens with it again.
      setRefused(title)
      setOpen('rename')
      toastError(err)
    },
    onSettled: () => client.invalidateQueries({ queryKey: keys.chats() }),
  })
  const remove = useMutation({
    mutationFn: () => {
      stopAnswer(chat.id)
      return api.chats.remove(chat.id)
    },
    onSuccess: async () => {
      close()
      client.setQueriesData<List<Chat>>(lists, (l) => l && { ...l, items: l.items.filter((c) => c.id !== chat.id), total: l.total - 1 })
      if (current) await navigate({ to: '/chat', search: {}, replace: true })
      client.removeQueries({ queryKey: keys.chat(chat.id) })
    },
    onError: toastError,
  })
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    const value = new FormData(e.currentTarget).get('title')
    const title = typeof value === 'string' ? value.trim() : ''
    if (title && title !== chat.title) rename.mutate(title)
    else close()
  }
  return (
    <>
      <Menu trigger={<IconButton ref={trigger} size={size} label={t('chatActions', { title: chat.title || t('untitled') })} className={className}><EllipsisIcon /></IconButton>}>
        <MenuItem icon={<PencilIcon />} onSelect={() => { setRefused(undefined); setOpen('rename') }}>{t('rename')}</MenuItem>
        <MenuItem icon={<Trash2Icon />} danger onSelect={() => setOpen('delete')}>{t('delete')}</MenuItem>
      </Menu>
      <Dialog open={open === 'rename'} onOpenChange={close} size="sm" title={t('renameTitle')} footer={<Button variant="primary" type="submit" form={`rename-${chat.id}`}>{t('save')}</Button>}>
        <form id={`rename-${chat.id}`} onSubmit={submit}>
          <Field label={t('name')}><Input name="title" ref={input} defaultValue={refused ?? chat.title} maxLength={200} autoComplete="off" onFocus={(e) => e.target.select()} /></Field>
        </form>
      </Dialog>
      <ConfirmDialog open={open === 'delete'} onOpenChange={close} title={t('deleteTitle')} description={t('deleteText', { title: chat.title || t('untitled') })} confirmLabel={t('delete')} busy={remove.isPending} onConfirm={() => remove.mutate()} />
    </>
  )
}
