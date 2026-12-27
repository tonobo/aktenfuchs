import { useInfiniteQuery } from '@tanstack/react-query'
import { getRouteApi, Link } from '@tanstack/react-router'
import { CalendarIcon, ChevronRightIcon, QuoteIcon, SearchIcon, XIcon } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { infinite, type SearchHit, type SearchResult } from '@/api'
import { flashFox, setFoxActivity } from '@/app/fox'
import { setScope, useScope } from '@/app/scope'
import { DocumentAmount, DocumentBadges, DocumentByline, DocumentThumb } from '@/components/document'
import { cn } from '@/lib/cn'
import { useIsWide } from '@/lib/store'
import { Fox } from '@/mascot'
import { FilterBar, usePeriodLabel } from '@/pages/archive/filters'
import { countFilters, NO_FILTER, type Filter } from '@/pages/archive/filters/model'
import type { SearchSearch } from '@/router'
import { Badge, Banner, Button, Chip, EmptyState, errorText, Page, Skeleton } from '@/ui'
import { hitText, snippetParts, withoutPhrase } from './query'

const route = getRouteApi('/app/search')
const TYPING_MS = 350
/** Nothing is broken, and the settings say more. */
const CALM = { ai_cap: 'degradedCap', ai_not_allowed: 'degradedNotAllowed', ai_own: 'degradedOwn', no_meaning: 'degradedNoMeaning' } as const

export function SearchPage() {
  const { t } = useTranslation('search')
  const { q = '', noPeriod, sort: _s, dir: _d, ...filter } = route.useSearch()
  const navigate = route.useNavigate()
  const scope = useScope()
  // Taking the period back lasts as long as its words stay in the text.
  const plain = noPeriod && q.includes(noPeriod) ? 1 : undefined
  const found = useInfiniteQuery(infinite.search({ q, ...filter, tenant: scope, noPeriod: plain }))
  const change = (patch: Partial<SearchSearch>) => void navigate({ search: (s) => ({ ...s, ...patch }), replace: true, resetScroll: false })

  const active = q.trim() !== ''
  const pages = active ? found.data?.pages : undefined
  const data = pages?.[0]
  const items = useMemo(() => {
    // The ranking may move between two pages, and a hit could come twice.
    const seen = new Set<string>()
    return (pages ?? []).flatMap((p) => p.items).filter((h) => !seen.has(h.document.id) && seen.add(h.document.id))
  }, [pages])
  const fresh = found.isSuccess && !found.isPlaceholderData
  const nothing = active && fresh && items.length === 0
  useEffect(() => {
    setFoxActivity('search', active && found.isFetching ? 'search' : null)
    return () => setFoxActivity('search', null)
  }, [active, found.isFetching])
  useEffect(() => {
    if (nothing) flashFox('confused')
  }, [nothing, q])

  // Hits that only mean the same come second, however well they scored: people look for their words first.
  const literal = items.filter((h) => h.matched.some((m) => m !== 'vector'))
  const similar = items.filter((h) => h.matched.every((m) => m === 'vector'))
  const filters = countFilters(filter) + (scope ? 1 : 0)

  return (
    <Page title={t('title')} meta={data && !nothing && <span role="status">{t('count', { count: data.total })}</span>}>
      <SearchField q={q} onChange={(text) => change({ q: text || undefined })} />
      <FilterBar filter={filter} onChange={change} total={data?.total}>
        {data && <Understood q={q} filter={filter} interpreted={data.interpreted} onChange={change} />}
      </FilterBar>
      {data?.degraded && (data.degradedReason && data.degradedReason in CALM ? (
        <p className="mb-5 text-sm text-ink-2">{t(CALM[data.degradedReason as keyof typeof CALM])} <Link to="/settings/$section" params={{ section: 'ai' }} className="font-medium text-ink underline underline-offset-2">{t('degradedMore')}</Link></p>
      ) : (
        <Banner tone="warn" className="mb-5" title={t('degraded')}>{t(data.degradedReason === 'not_configured' ? 'degradedOff' : 'degradedText')}</Banner>
      ))}
      {!active && <Start onPick={(text) => change({ q: text })} />}
      {active && found.isPending && <div className="flex flex-col gap-4">{[1, 2, 3, 4].map((n) => <Skeleton key={n} className="h-24" />)}</div>}
      {active && found.isError && !data && <Banner tone="danger" action={<Button size="sm" onClick={() => void found.refetch()}>{t('retry')}</Button>}>{errorText(found.error)}</Banner>}
      {nothing && (
        <EmptyState
          art={<Fox state="confused" size={144} />}
          title={t('nothing', { q })}
          action={
            <>
              {filters > 0 && <Button onClick={() => { change(NO_FILTER); setScope(null) }}>{t('archive:filter.clear')}</Button>}
              <Button asChild variant="primary"><Link to="/chat" search={{ q }}>{t('ask')}</Link></Button>
            </>
          }
        >
          {t(filters > 0 ? 'nothingFiltered' : 'nothingText')}
        </EmptyState>
      )}
      {data && !nothing && (
        <div className={cn('transition-opacity duration-150', found.isPlaceholderData && 'opacity-50')}>
          <AskRow q={q} />
          <Hits hits={literal} q={q} />
          {similar.length > 0 && (
            <section aria-labelledby="similar" className={literal.length ? 'mt-10' : 'mt-4'}>
              <h2 id="similar" className="text-lg">{t('similar')}</h2>
              <p className="mt-0.5 mb-2 text-sm text-ink-2">{t('similarText')}</p>
              <Hits hits={similar} q={q} similar />
            </section>
          )}
          {data.total > items.length && (
            <div className="mt-8 flex flex-col items-center gap-3 text-center text-sm text-ink-2">
              <p>{t('shown', { count: items.length, total: data.total })}</p>
              {found.isFetchNextPageError && <Banner tone="danger">{errorText(found.error)}</Banner>}
              {found.hasNextPage ? <Button busy={found.isFetchingNextPage} onClick={() => void found.fetchNextPage()}>{t('loadMore')}</Button> : <p>{t('narrow')}</p>}
            </div>
          )}
        </div>
      )}
    </Page>
  )
}

/** Follows the address, and writes to it once the typing pauses. */
function SearchField({ q, onChange }: { q: string; onChange: (q: string) => void }) {
  const { t } = useTranslation('search')
  const wide = useIsWide()
  const input = useRef<HTMLInputElement>(null)
  const [draft, setDraft] = useState<string | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const commit = (text: string) => {
    clearTimeout(timer.current)
    onChange(text.trim())
    setDraft(null)
  }
  const text = draft ?? q
  return (
    <form role="search" className="relative mb-4" onSubmit={(e) => { e.preventDefault(); commit(text); if (!wide) input.current?.blur() }}>
      <SearchIcon aria-hidden className="pointer-events-none absolute top-1/2 left-4 size-5 -translate-y-1/2 text-ink-2" />
      <input
        ref={input}
        type="search"
        enterKeyHint="search"
        autoFocus={wide || q === ''}
        aria-label={t('title')}
        placeholder={t('placeholder')}
        autoComplete="off"
        value={text}
        onChange={(e) => {
          const next = e.target.value
          setDraft(next)
          clearTimeout(timer.current)
          timer.current = setTimeout(() => onChange(next.trim()), TYPING_MS)
        }}
        onBlur={() => draft !== null && commit(draft)}
        className="h-13 w-full rounded-full border border-line-strong/60 bg-card pr-13 pl-12 text-base text-ink placeholder:text-ink-3 hover:border-line-strong focus-visible:border-fox focus-visible:outline-offset-0"
      />
      {text && (
        <button type="button" aria-label={t('clear')} onClick={() => { commit(''); input.current?.focus() }} className="absolute top-1/2 right-1.5 grid size-10 -translate-y-1/2 place-items-center rounded-full text-ink-2 hover:bg-hover hover:text-ink">
          <XIcon className="size-[1.125rem]" />
        </button>
      )}
    </form>
  )
}

/** What the server read out of the text: a period and phrases, each to be taken back. */
function Understood({ q, filter, interpreted, onChange }: { q: string; filter: Filter; interpreted: SearchResult['interpreted']; onChange: (patch: Partial<SearchSearch>) => void }) {
  const { t } = useTranslation('search')
  const label = usePeriodLabel()
  const chip = 'h-10! shrink-0 border-transparent! bg-spruce-soft! pl-3! text-sm! text-spruce! md:h-9! [&>button]:text-spruce'
  const { periodText } = interpreted
  // Dates that people chose themselves win over the ones in the text.
  const period = filter.from || filter.to ? '' : label(interpreted)
  return (
    <>
      {period && (
        <Chip className={chip} onRemove={periodText ? () => onChange({ noPeriod: periodText }) : undefined} removeLabel={t('dropPeriod', { period: periodText })}>
          <CalendarIcon aria-hidden className="mr-1.5 inline size-4 align-[-0.1875rem]" />{period}
        </Chip>
      )}
      {interpreted.phrases.map((p) => (
        <Chip key={p} className={chip} onRemove={() => onChange({ q: withoutPhrase(q, p) })} removeLabel={t('dropPhrase', { phrase: p })}>
          <QuoteIcon aria-hidden className="mr-1.5 inline size-3.5 align-[-0.125rem]" />{t('exactly', { phrase: p })}
        </Chip>
      ))}
    </>
  )
}

function AskRow({ q }: { q: string }) {
  const { t } = useTranslation('search')
  return (
    <Link to="/chat" search={{ q }} className="group mb-2 flex min-h-14 items-center gap-3 rounded-md bg-fox-soft px-3 py-1.5 md:max-w-xl">
      <Fox state="idle" variant="mark" size={32} className="shrink-0" />
      <span className="min-w-0 flex-1 text-sm font-semibold text-fox-text">{t('ask')}</span>
      <ChevronRightIcon aria-hidden className="size-5 text-fox-text transition-transform duration-150 group-hover:translate-x-0.5" />
    </Link>
  )
}

function Hits({ hits, q, similar }: { hits: SearchHit[]; q: string; similar?: boolean }) {
  return <ul className="divide-y divide-line">{hits.map((h) => <Hit key={h.document.id} hit={h} q={q} similar={similar} />)}</ul>
}

function Hit({ hit: { document: doc, snippets: all, matched }, q, similar }: { hit: SearchHit; q: string; similar?: boolean }) {
  const { t } = useTranslation('search')
  const open = (page?: number, text?: string) => ({ to: '/documents/$documentId', params: { documentId: doc.id }, search: { ...(page ? { page } : {}), ...(text ? { q: text } : {}) } }) as const
  // The first line of a letter is often its title, which already stands above.
  const snippets = all.filter((s) => snippetParts(s.html).map((p) => p.text).join('').trim() !== doc.title)
  const [best = all[0]] = snippets
  return (
    <li className="py-4">
      <div className="flex gap-4">
        <Link {...open(best?.page, best && hitText(best.html, q))} tabIndex={-1} aria-hidden className="pl-1"><DocumentThumb doc={doc} size="md" className="max-md:w-12!" /></Link>
        <div className="min-w-0 flex-1">
          <div className="flex items-start gap-4">
            <div className="min-w-0 flex-1">
              <Link {...open(best?.page, best && hitText(best.html, q))} className="font-semibold hover:underline">{doc.title}</Link>
              <DocumentByline doc={doc} />
            </div>
            <DocumentAmount doc={doc} />
          </div>
          <div className="mt-1.5 flex flex-wrap gap-1.5 empty:hidden">
            {matched.includes('exact') && <Badge tone="fox">{t('exact')}</Badge>}
            <DocumentBadges doc={doc} />
          </div>
          {snippets.length > 0 && (
            <ul className="mt-1.5 -ml-2">
              {snippets.map((s, i) => (
                <li key={i}>
                  <Link {...open(s.page, similar ? undefined : hitText(s.html, q))} className="flex items-baseline gap-3 rounded-sm px-2 py-1.5 text-sm hover:bg-hover">
                    <span className="num w-13 shrink-0 text-xs font-medium text-ink-2">{t('page', { n: s.page })}</span>
                    <Snippet html={s.html} />
                  </Link>
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
    </li>
  )
}

function Snippet({ html }: { html: string }): ReactNode {
  return <span className="line-clamp-2 min-w-0 text-ink-2">{snippetParts(html).map((p, i) => (p.hit ? <mark key={i} className="font-medium text-ink">{p.text}</mark> : p.text))}</span>
}

function Start({ onPick }: { onPick: (q: string) => void }) {
  const { t } = useTranslation('search')
  const examples = ['period', 'amount', 'phrase', 'number'] as const
  return (
    <div className="grid gap-8 py-4 md:grid-cols-[auto_1fr] md:items-center md:gap-12 md:py-10">
      <Fox state="search" size={168} className="mx-auto" />
      <div>
        <h2 className="text-xl">{t('start')}</h2>
        <ul className="mt-3 max-w-xl divide-y divide-line">
          {examples.map((k) => (
            <li key={k}>
              <button type="button" onClick={() => onPick(t(`example.${k}`))} className="flex min-h-13 w-full flex-wrap items-center gap-x-4 rounded-sm py-2 text-left hover:text-fox-text">
                <span className="font-semibold">{t(`example.${k}`)}</span>
                <span className="text-sm text-ink-2">{t(`example.${k}Text`)}</span>
              </button>
            </li>
          ))}
        </ul>
      </div>
    </div>
  )
}
