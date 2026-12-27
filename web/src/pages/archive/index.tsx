import { useInfiniteQuery } from '@tanstack/react-query'
import { getRouteApi, Link } from '@tanstack/react-router'
import { ArrowDownIcon, ArrowUpIcon, LayoutGridIcon, ListChecksIcon, ListIcon } from 'lucide-react'
import { useCallback, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, infinite, type Document, type DocumentFilter } from '@/api'
import { isLarge } from '@/app/documents'
import { setScope, useScope } from '@/app/scope'
import { cn } from '@/lib/cn'
import { localDay, useFormat } from '@/lib/format'
import { useHotkeys } from '@/lib/hotkeys'
import { useIsWide } from '@/lib/store'
import { Fox } from '@/mascot'
import type { ArchiveSearch } from '@/router'
import { Banner, Button, EmptyState, errorText, IconButton, Menu, MenuItem, MenuLabel, MenuRadio, MenuSeparator, Page, Segmented, Skeleton, Spinner, toastError } from '@/ui'
import { BulkBar } from './bulk-bar'
import { FilterBar } from './filters'
import { countFilters, NO_FILTER } from './filters/model'
import { GridCard, ListRow } from './row'
import { useSelection } from './selection'
import { EndSentinel, Windowed } from './window'

const route = getRouteApi('/app/archive')
/** Large pages: a short list is fetched again as a whole when something changes. */
const PAGE = 200
type SortKey = NonNullable<DocumentFilter['sort']>
const SORTS: SortKey[] = ['date', 'added', 'title', 'amount']

/** Shared documents may still be in the inbox of their owner, so they are not limited to filed ones. */
const statusOf = (f: ArchiveSearch) => f.status ?? (f.shared === 'with_me' ? undefined : 'filed')

export function ArchivePage() {
  const { t } = useTranslation('archive')
  const { view = 'list', sort = 'date', dir = sort === 'title' ? 'asc' : 'desc', ...filter } = route.useSearch()
  const navigate = route.useNavigate()
  const tenant = useScope()
  const wide = useIsWide()
  const query: DocumentFilter = { ...filter, status: statusOf(filter), sort, dir, tenant }
  const list = useInfiniteQuery({
    ...infinite.documents(query, PAGE),
    // Coming back to a long list must not load all of it again. Changes still arrive through events.
    refetchOnMount: (q) => !isLarge(q.state.data),
    refetchOnWindowFocus: (q) => !isLarge(q.state.data),
  })
  const { fetchNextPage } = list
  const docs = useMemo(() => {
    // A document that arrives while someone scrolls shifts the pages, and one could come twice.
    const seen = new Set<string>()
    return (list.data?.pages ?? []).flatMap((p) => p.items).filter((d) => !seen.has(d.id) && seen.add(d.id))
  }, [list.data])
  const total = list.data?.pages[0]?.total ?? 0
  const selection = useSelection(JSON.stringify(query), docs)
  const { chosen, selecting, toggle, choose, clear } = selection
  const [collecting, setCollecting] = useState(false)
  const trash = filter.status === 'trashed'
  const filters = countFilters(filter) + (tenant ? 1 : 0)

  const change = (patch: Partial<ArchiveSearch>) => void navigate({ search: (s) => ({ ...s, ...patch }), replace: true, resetScroll: false })
  const more = useCallback(() => void fetchNextPage(), [fetchNextPage])

  /** Everything the filters match, also what was not loaded yet. */
  async function chooseAll() {
    if (docs.length >= total) return choose(docs)
    setCollecting(true)
    try {
      const all: Document[] = []
      let cursor: string | undefined
      do {
        const page = await api.documents.list({ ...query, cursor, limit: 200 })
        all.push(...page.items)
        cursor = page.nextCursor ?? undefined
      } while (cursor)
      choose(all)
    } catch (err) {
      toastError(err)
    } finally {
      setCollecting(false)
    }
  }

  const step = (by: 1 | -1) => {
    const rows = [...document.querySelectorAll<HTMLElement>('[data-row]')]
    const at = rows.indexOf(document.activeElement as HTMLElement)
    const next = at < 0 ? rows.find((r) => r.getBoundingClientRect().top > 80) : rows[at + by]
    next?.focus({ preventScroll: true })
    next?.scrollIntoView({ block: 'nearest' })
  }
  useHotkeys({
    j: () => step(1),
    k: () => step(-1),
    x: () => {
      const id = document.activeElement?.closest('[data-doc]')?.getAttribute('data-doc')
      const doc = docs.find((d) => d.id === id)
      if (doc) toggle(doc)
    },
    ...(selecting ? { Escape: clear, 'mod+a': () => void chooseAll() } : {}),
  })

  const columns = view === 'grid'
  const groupOf = useCallback((d: Document) => (view === 'grid' ? undefined : monthOf(d, sort)), [sort, view])
  return (
    <Page
      title={trash ? t('trashTitle') : t('title')}
      meta={list.isSuccess && total > 0 && <span className="max-md:sr-only">{t('count', { count: total })}</span>}
      actions={
        <>
          <SortMenu sort={sort} dir={dir} onChange={(s, d) => change({ sort: s === 'date' ? undefined : s, dir: d === (s === 'title' ? 'asc' : 'desc') ? undefined : d })} />
          {wide ? (
            <Segmented
              label={t('view.label')}
              value={view}
              onChange={(v) => change({ view: v === 'list' ? undefined : v })}
              options={[{ value: 'list', label: <ListIcon />, title: t('view.list') }, { value: 'grid', label: <LayoutGridIcon />, title: t('view.grid') }]}
            />
          ) : (
            <IconButton label={t(columns ? 'view.list' : 'view.grid')} onClick={() => change({ view: columns ? undefined : 'grid' })}>{columns ? <ListIcon /> : <LayoutGridIcon />}</IconButton>
          )}
          {docs.length > 0 && <IconButton label={t(selecting ? 'select.end' : 'select.start')} active={selecting} onClick={selecting ? clear : selection.start}><ListChecksIcon /></IconButton>}
        </>
      }
    >
      <FilterBar filter={filter} total={list.isSuccess ? total : undefined} onChange={change} />
      {list.isPending && <Loading grid={columns} />}
      {list.isError && docs.length === 0 && <Banner tone="danger" action={<Button size="sm" onClick={() => void list.refetch()}>{t('retry')}</Button>}>{errorText(list.error)}</Banner>}
      {list.isSuccess && docs.length === 0 && <Empty trash={trash} filters={filters - (trash ? 1 : 0)} onReset={() => { change({ ...NO_FILTER, status: trash ? 'trashed' : undefined }); setScope(null) }} />}
      <div className={cn('transition-opacity duration-150', list.isPlaceholderData && 'opacity-50')}>
        <Windowed docs={docs} groupOf={groupOf} grid={columns} layout={`${view}-${wide}`} estimate={(n) => (columns ? Math.ceil(n / (wide ? 6 : 2)) * 330 : n * (wide ? 79 : 86))}>
          {(block, offset) => (
            <ul className={columns ? 'grid grid-cols-2 gap-x-5 gap-y-7 pt-1 pb-7 pl-1 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6' : undefined}>
              {block.map((d, i) => {
                const Item = columns ? GridCard : ListRow
                const previous = docs[offset + i - 1]
                const group = groupOf(d)
                const opens = group !== undefined && (!previous || groupOf(previous) !== group)
                return (
                  <li key={d.id} data-doc={d.id} aria-setsize={total} aria-posinset={offset + i + 1} className={cn(opens ? 'contents' : !columns && 'border-t border-line')}>
                    {opens && <GroupTitle group={group} first={!previous} />}
                    <Item doc={d} chosen={chosen.has(d.id)} selecting={selecting} onToggle={toggle} />
                  </li>
                )
              })}
            </ul>
          )}
        </Windowed>
      </div>
      <EndSentinel onNear={more} active={list.hasNextPage && !list.isFetchingNextPage && !list.isError} />
      {list.isFetchingNextPage && <div className="grid h-20 place-items-center text-ink-2" role="status" aria-label={t('loading')}><Spinner /></div>}
      {list.isFetchNextPageError && <Banner tone="danger" className="mt-4" action={<Button size="sm" onClick={more}>{t('retry')}</Button>}>{errorText(list.error)}</Banner>}
      {selecting && (
        <BulkBar
          chosen={chosen}
          trash={trash}
          onClear={clear}
          extra={chosen.size < total && <Button variant="quiet" size="sm" className="text-fox-text max-md:hidden" busy={collecting} onClick={() => void chooseAll()}>{t('select.all', { count: total })}</Button>}
        />
      )}
    </Page>
  )
}

/** Month of a document, `''` without a date, undefined when the order has nothing to do with time. */
function monthOf(d: Document, sort: SortKey): string | undefined {
  if (sort === 'date') return d.docDate?.slice(0, 7) ?? ''
  return sort === 'added' ? localDay(0, new Date(d.addedAt)).slice(0, 7) : undefined
}

function GroupTitle({ group, first }: { group: string; first: boolean }) {
  const { t } = useTranslation('archive')
  const { month } = useFormat()
  return <h2 className={cn('pb-2 text-base', first ? 'pt-1' : 'pt-7')}>{group ? month(group) : t('domain:noDate')}</h2>
}

function SortMenu({ sort, dir, onChange }: { sort: SortKey; dir: 'asc' | 'desc'; onChange: (sort: SortKey, dir: 'asc' | 'desc') => void }) {
  const { t } = useTranslation('archive')
  const Arrow = dir === 'asc' ? ArrowUpIcon : ArrowDownIcon
  return (
    <Menu trigger={<Button variant="quiet" aria-label={t('sort.current', { by: t(`sort.${sort}`), dir: t(`sort.${sort}_${dir}`) })} icon={<Arrow />}><span className="max-md:sr-only">{t(`sort.${sort}`)}</span></Button>}>
      <MenuLabel>{t('sort.label')}</MenuLabel>
      <MenuRadio value={sort} onChange={(s) => onChange(s, s === 'title' ? 'asc' : 'desc')} options={SORTS.map((value) => ({ value, label: t(`sort.${value}`) }))} />
      <MenuSeparator />
      {(['desc', 'asc'] as const).map((d) => <MenuItem key={d} icon={d === 'asc' ? <ArrowUpIcon /> : <ArrowDownIcon />} className={dir === d ? 'bg-fox-soft text-fox-text' : undefined} onSelect={() => onChange(sort, d)}>{t(`sort.${sort}_${d}`)}</MenuItem>)}
    </Menu>
  )
}

function Empty({ trash, filters, onReset }: { trash: boolean; filters: number; onReset: () => void }) {
  const { t } = useTranslation('archive')
  if (filters > 0) return <EmptyState art={<Fox state="confused" size={144} />} title={t('noMatch')} action={<Button onClick={onReset}>{t('filter.clear')}</Button>}>{t('noMatchText')}</EmptyState>
  if (trash) return <EmptyState art={<Fox state="sleep" size={144} />} title={t('trashEmpty')}>{t('trashEmptyText')}</EmptyState>
  return (
    <EmptyState art={<Fox state="search" size={144} />} title={t('empty')} action={<><Button asChild variant="primary"><Link to="/inbox">{t('toInbox')}</Link></Button><Button asChild><Link to="/upload">{t('toUpload')}</Link></Button></>}>
      {t('emptyText')}
    </EmptyState>
  )
}

function Loading({ grid }: { grid: boolean }) {
  return grid ? (
    <div className="grid grid-cols-2 gap-5 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6">{Array.from({ length: 12 }, (_, i) => <Skeleton key={i} className="aspect-[1/1.6]" />)}</div>
  ) : (
    <div className="flex flex-col gap-4">{Array.from({ length: 8 }, (_, i) => <Skeleton key={i} className="h-14" />)}</div>
  )
}
