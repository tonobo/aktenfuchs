import { useQuery } from '@tanstack/react-query'
import { useNavigate, useParams } from '@tanstack/react-router'
import {
  BuildingIcon, CornerDownLeftIcon, FileQuestionIcon, LanguagesIcon, MessageCirclePlusIcon, MoonIcon, ScanLineIcon, SearchIcon, SunIcon, TagIcon, Trash2Icon, UploadIcon, UserRoundIcon, UsersIcon, XIcon,
} from 'lucide-react'
import { Dialog as RDialog } from 'radix-ui'
import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries } from '@/api'
import { setScope, useScope } from '@/app/scope'
import { useMe, useUpdateMe } from '@/app/session'
import { DocumentByline, DocumentThumb, NoAiBadge } from '@/components/document'
import { cn } from '@/lib/cn'
import { Fox } from '@/mascot'
import { NAV, SETTINGS } from '@/shell/nav'
import { Kbd, Spinner } from '@/ui'
import { looksLikeQuestion, matches } from './items'

type Item = { key: string; icon: ReactNode; label: string; detail?: ReactNode; hint?: ReactNode; tall?: boolean; run: () => void }
type Group = { key: string; title?: string; items: Item[] }
const PAUSE_MS = 120

/** Finds documents, tags, senders, pages and actions, and hands questions to the fox. The shell mounts it only while it is open. */
export function CommandPalette({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('palette')
  const id = useId()
  const list = useRef<HTMLDivElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const [q, setQ] = useState('')
  const [active, setActive] = useState(0)
  const { groups, loading } = useGroups(q.trim())
  const items = groups.flatMap((g) => g.items)
  const current = Math.min(active, items.length - 1)

  const run = (item: Item | undefined) => {
    if (!item) return
    onOpenChange(false)
    item.run()
  }
  const go = (to: number) => {
    setActive(to)
    // At the top, the heading of the first group comes into view again as well.
    if (to === 0) list.current?.scrollTo({ top: 0 })
    else document.getElementById(`${id}-${to}`)?.scrollIntoView({ block: 'nearest' })
  }
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.nativeEvent.isComposing) return
    if (e.key === 'ArrowDown' || (e.ctrlKey && e.key === 'n')) go((current + 1) % Math.max(items.length, 1))
    else if (e.key === 'ArrowUp' || (e.ctrlKey && e.key === 'p')) go((current - 1 + items.length) % Math.max(items.length, 1))
    else if (e.key === 'Enter') run(items[current])
    else if ((e.ctrlKey || e.metaKey) && e.key === 'k') onOpenChange(false)
    else return
    e.preventDefault()
  }

  let index = -1
  return (
    <RDialog.Root open={open} onOpenChange={onOpenChange}>
      <RDialog.Portal>
        <RDialog.Overlay className="fixed inset-0 z-50 animate-fade bg-scrim" />
        {/* At the top on every screen: on phones the keyboard covers the lower half. */}
        <RDialog.Content
          aria-describedby={undefined}
          onKeyDown={onKeyDown}
          onOpenAutoFocus={(e) => {
            e.preventDefault()
            input.current?.focus()
          }}
          className="fixed inset-x-0 top-0 z-50 flex max-h-dvh animate-pop flex-col overflow-hidden rounded-b-lg bg-sheet pt-[env(safe-area-inset-top)] shadow-float outline-none md:inset-x-auto md:top-[12vh] md:left-1/2 md:max-h-[min(36rem,76dvh)] md:w-[40rem] md:-translate-x-1/2 md:rounded-lg md:pt-0"
        >
          <RDialog.Title className="sr-only">{t('title')}</RDialog.Title>
          <div className="flex h-15 shrink-0 items-center gap-3 border-b border-line pr-2 pl-5">
            {loading ? <Spinner className="size-5 text-ink-2" /> : <SearchIcon aria-hidden className="size-5 shrink-0 text-ink-2" />}
            <input
              ref={input}
              value={q}
              onChange={(e) => {
                setQ(e.target.value)
                go(0)
              }}
              role="combobox"
              aria-expanded
              aria-controls={id}
              aria-activedescendant={items.length ? `${id}-${current}` : undefined}
              aria-autocomplete="list"
              aria-label={t('title')}
              placeholder={t('placeholder')}
              autoComplete="off"
              autoCorrect="off"
              spellCheck={false}
              enterKeyHint="go"
              className="h-full min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-ink-3"
            />
            <RDialog.Close aria-label={t('close')} className="touch grid size-11 shrink-0 place-items-center rounded-md text-ink-2 hover:bg-hover hover:text-ink">
              <XIcon className="size-5 md:hidden" />
              <span className="max-md:hidden"><Kbd>{t('esc')}</Kbd></span>
            </RDialog.Close>
          </div>
          <div ref={list} id={id} role="listbox" aria-label={t('results')} className="min-h-0 flex-1 scroll-py-2 overflow-y-auto overscroll-contain p-2">
            {groups.map((g) => (
              <div key={g.key} role="group" aria-labelledby={g.title ? `${id}-g-${g.key}` : undefined} className="not-first:mt-2">
                {g.title && <div id={`${id}-g-${g.key}`} className="px-3 pt-2 pb-1 text-xs font-medium text-ink-2">{g.title}</div>}
                {g.items.map((item) => {
                  const i = ++index
                  return (
                    <div
                      key={item.key}
                      id={`${id}-${i}`}
                      role="option"
                      aria-selected={i === current}
                      // Keeps the focus, and the keyboard on phones, in the text field.
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={() => run(item)}
                      onPointerMove={i === current ? undefined : () => setActive(i)}
                      className={cn('flex cursor-pointer items-center gap-3.5 rounded-sm px-3 text-sm [&>svg]:size-[1.125rem] [&>svg]:shrink-0 [&>svg:not(.fox)]:text-ink-2', item.tall ? 'min-h-16 py-2' : 'min-h-12 md:min-h-10', i === current && 'bg-hover')}
                    >
                      {item.icon}
                      <span className="min-w-0 flex-1">
                        <span className="block truncate font-medium">{item.label}</span>
                        {item.detail}
                      </span>
                      {item.hint}
                      <CornerDownLeftIcon aria-hidden className={cn('size-4! max-md:hidden', i !== current && 'invisible')} />
                    </div>
                  )
                })}
              </div>
            ))}
          </div>
        </RDialog.Content>
      </RDialog.Portal>
    </RDialog.Root>
  )
}

function useSettled(value: string): string {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), PAUSE_MS)
    return () => clearTimeout(timer)
  }, [value])
  return settled
}

function useGroups(q: string): { groups: Group[]; loading: boolean } {
  const { t } = useTranslation('palette')
  const navigate = useNavigate()
  const { documentId } = useParams({ strict: false })
  const { data: doc } = useQuery({ ...queries.document(documentId ?? ''), enabled: false })
  const { user, tenants, features } = useMe()
  const scope = useScope()
  const update = useUpdateMe()
  const settled = useSettled(q)
  const quick = useQuery(queries.quickSearch(settled))
  const found = q.length > 1 ? quick.data : undefined

  /** The hit may belong to someone else than the owner chosen in the sidebar. */
  const showAll = (tenantId: string) => scope && scope !== tenantId && setScope(null)
  const ownerHint = (tenantId: string) => {
    const owner = tenants.find((x) => x.id === tenantId)
    return owner && owner.id !== user.personalTenantId ? <span className="max-w-32 shrink-0 truncate text-xs text-ink-2">{owner.name}</span> : undefined
  }

  const ask: Item = { key: 'ask', icon: <Fox state="idle" variant="mark" size={24} className="-mx-[0.1875rem] size-6!" />, label: t('ask', { q }), run: () => void navigate({ to: '/chat', search: { q } }) }
  const search: Item = { key: 'search', icon: <SearchIcon />, label: t('search', { q }), run: () => void navigate({ to: '/search', search: { q } }) }
  const first = !features.ai ? [search] : looksLikeQuestion(q) ? [ask, search] : [search, ask]

  const pages: Item[] = [...NAV, SETTINGS].map((n) => ({
    key: n.key,
    icon: <n.icon />,
    label: t(`shell:nav.${n.key}`),
    hint: <span aria-hidden className="flex gap-1 max-md:hidden">{n.hotkey.toUpperCase().split(' ').map((k) => <Kbd key={k}>{k}</Kbd>)}</span>,
    run: () => void navigate({ to: n.to }),
  }))
  const dark = document.documentElement.dataset.theme === 'dark'
  const other = user.locale === 'de' ? 'en' : 'de'
  const owners = tenants.filter((x) => x.kind !== 'virtual')
  const actions: (Item & { words?: string })[] = [
    ...(documentId && doc && doc.aiPolicy !== 'none' && features.ai ? [{ key: 'askDocument', icon: <FileQuestionIcon />, label: t('askDocument', { title: doc.title }), run: () => void navigate({ to: '/chat', search: { documentId } }) }] : []),
    { key: 'scan', icon: <ScanLineIcon />, label: t('scan'), words: t('scanWords'), run: () => void navigate({ to: '/camera' }) },
    { key: 'upload', icon: <UploadIcon />, label: t('upload'), run: () => void navigate({ to: '/upload' }) },
    ...(features.ai ? [{ key: 'newChat', icon: <MessageCirclePlusIcon />, label: t('newChat'), run: () => void navigate({ to: '/chat' }) }] : []),
    { key: 'sharedWithMe', icon: <UsersIcon />, label: t('sharedWithMe'), run: () => void navigate({ to: '/archive', search: { shared: 'with_me' } }) },
    { key: 'trash', icon: <Trash2Icon />, label: t('trash'), run: () => void navigate({ to: '/archive', search: { status: 'trashed' } }) },
    { key: 'theme', icon: dark ? <SunIcon /> : <MoonIcon />, label: t(dark ? 'light' : 'dark'), words: t('themeWords'), run: () => update.mutate({ theme: dark ? 'light' : 'dark' }) },
    { key: 'language', icon: <LanguagesIcon />, label: t(`language.${other}`), run: () => update.mutate({ locale: other }) },
    ...(scope ? [{ key: 'scope-all', icon: <UsersIcon />, label: t('scopeAll'), run: () => setScope(null) }] : []),
    ...(owners.length > 1 ? owners.filter((o) => o.id !== scope).map((o) => ({ key: `scope-${o.id}`, icon: <UserRoundIcon />, label: t('scope', { name: o.name }), run: () => setScope(o.id) })) : []),
  ]

  if (!q)
    return {
      loading: false,
      groups: [
        // Without text only what most people need; the rest is found by typing.
        { key: 'actions', title: t('actions'), items: actions.filter((a) => ['askDocument', 'scan', 'upload', 'newChat', 'sharedWithMe'].includes(a.key)) },
        { key: 'pages', title: t('pages'), items: pages },
      ],
    }
  const groups: Group[] = [
    { key: 'first', items: first },
    {
      key: 'documents', title: t('documents'),
      items: (found?.documents ?? []).map((d) => ({
        key: d.id, tall: true, icon: <DocumentThumb doc={d} size="sm" className="w-8!" />, label: d.title, detail: <DocumentByline doc={d} className="text-xs!" />,
        hint: d.aiPolicy === 'none' ? <NoAiBadge /> : ownerHint(d.tenantId), run: () => void navigate({ to: '/documents/$documentId', params: { documentId: d.id } }),
      })),
    },
    {
      key: 'tags', title: t('tags'),
      items: (found?.tags ?? []).map((x) => ({
        key: x.id, icon: <TagIcon style={{ color: x.color }} />, label: x.name, hint: ownerHint(x.tenantId),
        run: () => { showAll(x.tenantId); void navigate({ to: '/archive', search: { tag: [x.id] } }) },
      })),
    },
    {
      key: 'senders', title: t('senders'),
      items: (found?.correspondents ?? []).map((x) => ({
        key: x.id, icon: <BuildingIcon />, label: x.name, hint: ownerHint(x.tenantId),
        run: () => { showAll(x.tenantId); void navigate({ to: '/archive', search: { correspondent: x.id } }) },
      })),
    },
    { key: 'pages', title: t('pages'), items: pages.filter((p) => matches(p.label, q)) },
    { key: 'actions', title: t('actions'), items: actions.filter((a) => matches(`${a.label} ${a.words ?? ''}`, q)) },
  ]
  return { loading: q.length > 1 && (quick.isFetching || settled !== q), groups: groups.filter((g) => g.items.length) }
}
