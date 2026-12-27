import { useQuery } from '@tanstack/react-query'
import { ChevronDownIcon, ChevronUpIcon, Maximize2Icon, SearchIcon, XIcon, ZoomInIcon, ZoomOutIcon } from 'lucide-react'
import { lazy, Suspense, useDeferredValue, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { contentUrl, queries, type DocumentDetail } from '@/api'
import { cn } from '@/lib/cn'
import { useIsWide } from '@/lib/store'
import { Banner, Button, errorText, IconButton, Input, Segmented, Skeleton } from '@/ui'
import { findRanges, segments, termsOf } from './matches'
import type { PdfHandle, PdfState } from './pdf-view'
import { clampZoom } from './zoom'

// pdf.js is the largest part of the app: only documents with pages load it.
const PdfView = lazy(() => import('./pdf-view').then((m) => ({ default: m.PdfView })))

type Mode = 'pages' | 'text' | 'rendered'

/** Pages, recognised text and the readable form of a mail or e-invoice, with one toolbar. Fills its parent. */
export function Viewer({ doc, page, q, onClose, onExpand, className }: { doc: DocumentDetail; page?: number; q?: string; onClose?: () => void; onExpand?: () => void; className?: string }) {
  const { t } = useTranslation('document')
  const wide = useIsWide()
  const archive = doc.files.find((f) => f.role === 'archive' && f.mime === 'application/pdf')
  const original = doc.files.find((f) => f.role === 'original')
  const rendered = doc.files.find((f) => f.role === 'rendered' && f.mime.startsWith('text/html'))
  // Without a PDF made from it, a picture is shown as it is.
  const picture = !archive && (original?.mime ?? doc.mime).startsWith('image/')
  const pdf = archive ? contentUrl(doc.id, 'archive', { version: archive.version }) : doc.mime === 'application/pdf' ? contentUrl(doc.id, 'original') : null
  const hasPages = doc.pageCount > 0 && (pdf !== null || picture)

  const modes: { value: Mode; label: string }[] = [
    ...(rendered ? [{ value: 'rendered' as const, label: t(doc.hasEInvoice ? 'viewer.invoice' : 'viewer.mail') }] : []),
    ...(hasPages ? [{ value: 'pages' as const, label: t('viewer.pages') }] : []),
    { value: 'text' as const, label: t('viewer.text') },
  ]
  // A mail or a bare XML invoice is only readable in its rendered form.
  const natural: Mode = hasPages && (doc.mime === 'application/pdf' || doc.mime.startsWith('image/') || !rendered || q) ? 'pages' : rendered ? 'rendered' : 'text'
  const [chosen, setMode] = useState<Mode | null>(null)
  const mode = modes.some((m) => m.value === chosen) ? (chosen ?? natural) : natural

  const [query, setQuery] = useState(q ?? '')
  const [linked, setLinked] = useState(q)
  // Another hit of the same document was opened.
  if (linked !== q) {
    setLinked(q)
    setQuery(q ?? '')
  }
  const [searching, setSearching] = useState(Boolean(q))
  const terms = useMemo(() => termsOf(query), [query])
  const settled = useDeferredValue(terms)
  const [zoom, setZoom] = useState(1)
  const [state, setState] = useState<PdfState>({ page: page ?? 1, pages: doc.pageCount, hits: 0, hit: 0 })
  const view = useRef<PdfHandle>(null)
  const inPdf = mode === 'pages' && !picture

  const searchBox = (
    <form
      role="search"
      className={"flex w-full min-w-0 items-center gap-1"}
      onSubmit={(e) => {
        e.preventDefault()
        view.current?.next(1)
      }}
    >
      <Input
        type="search"
        autoFocus={!q}
        aria-label={t('viewer.search')}
        placeholder={t('viewer.search')}
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && e.shiftKey) {
            e.preventDefault()
            view.current?.next(-1)
          } else if (e.key === 'Escape') {
            e.stopPropagation()
            setSearching(false)
            setQuery('')
          }
        }}
      />
      {inPdf && terms.length > 0 && <span role="status" className="num shrink-0 px-1 text-xs whitespace-nowrap text-ink-2">{state.hits ? t('viewer.hitOf', { hit: state.hit, hits: state.hits }) : t('viewer.noHits')}</span>}
      {inPdf && state.hits > 1 && (
        <>
          <IconButton size="sm" label={t('viewer.previous')} onClick={() => view.current?.next(-1)}><ChevronUpIcon /></IconButton>
          <IconButton size="sm" label={t('viewer.next')} onClick={() => view.current?.next(1)}><ChevronDownIcon /></IconButton>
        </>
      )}
      <IconButton size="sm" label={t('viewer.endSearch')} onClick={() => { setSearching(false); setQuery('') }}><XIcon /></IconButton>
    </form>
  )

  return (
    <div className={cn('flex min-h-0 flex-col bg-canvas', className)}>
      <div className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 border-b border-line px-2 py-1.5">
        {onClose && <IconButton label={t('close')} onClick={onClose}><XIcon /></IconButton>}
        {modes.length > 1 && <Segmented className={modes.length > 2 ? 'w-66 max-md:w-52' : undefined} label={t('viewer.mode')} value={mode} onChange={setMode} options={modes} />}
        <span className="flex-1" />
        {inPdf && wide && state.pages > 0 && <span className="num shrink-0 px-1 text-sm text-ink-2">{t('viewer.pageOf', { page: state.page, pages: state.pages })}</span>}
        <div className="flex shrink-0">
          {!searching && mode !== 'rendered' && !picture && <IconButton label={t('viewer.search')} onClick={() => setSearching(true)}><SearchIcon /></IconButton>}
          {mode === 'pages' && wide && (
            <>
              <IconButton label={t('viewer.zoomOut')} disabled={zoom <= 0.5} onClick={() => setZoom((z) => clampZoom(z / 1.25))}><ZoomOutIcon /></IconButton>
              <button type="button" title={t('viewer.fit')} aria-label={t('viewer.fit')} onClick={() => setZoom(1)} className="num h-10 min-w-12 rounded-md text-xs font-semibold text-ink-2 hover:bg-hover hover:text-ink">{Math.round(zoom * 100)} %</button>
              <IconButton label={t('viewer.zoomIn')} disabled={zoom >= 5} onClick={() => setZoom((z) => clampZoom(z * 1.25))}><ZoomInIcon /></IconButton>
            </>
          )}
          {onExpand && <IconButton label={t('viewer.expand')} onClick={onExpand}><Maximize2Icon /></IconButton>}
        </div>
        {searching && mode !== 'rendered' && searchBox}
      </div>
      {mode === 'pages' && pdf && (
        <Suspense fallback={<div className="min-h-0 flex-1 p-4"><Skeleton className="mx-auto aspect-[1/1.41] w-full max-w-3xl rounded-[0.25rem]" /></div>}>
          <PdfView ref={view} url={pdf} page={page} terms={settled} zoom={zoom} onZoom={setZoom} onState={setState} className="min-h-0 flex-1" />
        </Suspense>
      )}
      {mode === 'pages' && picture && <Picture url={contentUrl(doc.id, 'original')} zoom={zoom} title={doc.title} />}
      {mode === 'rendered' && (
        // `sandbox` without exceptions: no scripts, no forms, no way out of the frame. The server sends the same rule again.
        <iframe sandbox="" referrerPolicy="no-referrer" title={doc.title} src={contentUrl(doc.id, 'rendered', { version: rendered?.version })} className="min-h-0 w-full flex-1 border-0 bg-white" />
      )}
      {mode === 'text' && <TextView doc={doc} terms={settled} page={page} />}
      {inPdf && !wide && state.pages > 1 && <p className="num pointer-events-none absolute bottom-[max(1rem,env(safe-area-inset-bottom))] left-1/2 -translate-x-1/2 rounded-full bg-ink/80 px-3 py-1 text-xs font-semibold text-sheet">{t('viewer.pageOf', { page: state.page, pages: state.pages })}</p>}
    </div>
  )
}

function Picture({ url, zoom, title }: { url: string; zoom: number; title: string }) {
  return (
    <div className="min-h-0 flex-1 overflow-auto p-4">
      <img src={url} alt={title} className="mx-auto max-w-none bg-white shadow-card" style={{ width: `${Math.min(zoom, 5) * 100}%` }} />
    </div>
  )
}

/** What search and chat know about the document. For scans the only place where one can check it. */
function TextView({ doc, terms, page }: { doc: DocumentDetail; terms: readonly string[]; page?: number }) {
  const { t } = useTranslation('document')
  const { data, isPending, isError, error, refetch } = useQuery(queries.documentText(doc.id))
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (data && page && page > 1) box.current?.querySelector(`[data-n="${page}"]`)?.scrollIntoView({ block: 'start' })
  }, [data, page])
  let body: ReactNode
  if (isPending) body = <div className="flex flex-col gap-2">{[90, 75, 82, 60].map((w) => <span key={w} style={{ width: `${w}%` }}><Skeleton className="h-4" /></span>)}</div>
  else if (isError) body = <Banner tone="danger" action={<Button size="sm" onClick={() => void refetch()}>{t('retry')}</Button>}>{errorText(error)}</Banner>
  else if (!data.pages.some((p) => p.text.trim())) body = <p className="text-ink-2">{t('viewer.noText')}</p>
  else {
    body = data.pages.map((p) => (
      <section key={p.n} aria-label={t('viewer.pageN', { n: p.n })} data-n={p.n} className="border-line not-first:mt-6 not-first:border-t not-first:pt-6">
        <h3 className="mb-2 text-sm text-ink-2">{t('viewer.pageN', { n: p.n })}</h3>
        <p className="whitespace-pre-wrap">
          {segments(p.text, 0, findRanges(p.text, terms)).map((s, i) => (s.match === undefined ? s.text : <mark key={i}>{s.text}</mark>))}
        </p>
      </section>
    ))
  }
  return (
    <div ref={box} className="min-h-0 flex-1 overflow-auto overscroll-contain bg-sheet p-5 md:p-8" tabIndex={0} role="region" aria-label={t('viewer.text')}>
      <div className="mx-auto max-w-[44rem]" lang={doc.lang ?? undefined}>{body}</div>
    </div>
  )
}
