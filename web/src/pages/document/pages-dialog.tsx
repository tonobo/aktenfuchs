import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { RotateCwIcon, ScissorsIcon, Trash2Icon, UndoIcon } from 'lucide-react'
import { Fragment, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, contentUrl, keys, type DocumentDetail, type PageOp } from '@/api'
import { useDocumentActions } from '@/app/document-actions'
import { useUnsaved } from '@/app/unsaved'
import { drawPage, openPdf, type PDFDocumentProxy } from '@/components/document/viewer/pdf'
import { cn } from '@/lib/cn'
import { Banner, Button, Dialog, IconButton, Segmented, Spinner, toast, toastError } from '@/ui'
import { pageOps, rangesOf, type Edit } from './page-ops'

export type PagesMode = 'edit' | 'split'

/** Turns and removes pages, or cuts a pile of scans into separate documents. The original always stays. */
export function PagesDialog({ doc, mode: start, open, onOpenChange }: { doc: DocumentDetail; mode: PagesMode; open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const [mode, setMode] = useState<PagesMode>(start)
  const version = doc.files.find((f) => f.role === 'archive')?.version
  const { pdf, failed } = usePdf(contentUrl(doc.id, 'archive', { version }))
  const count = pdf?.numPages ?? doc.pageCount
  const [edits, setEdits] = useState<Record<number, Edit>>({})
  const [cuts, setCuts] = useState<Set<number>>(new Set())
  const [created, setCreated] = useState<string[] | null>(null)

  const apply = useMutation({
    mutationFn: (ops: PageOp[]) => api.documents.pages(doc.id, ops),
    onSuccess: (next) => {
      client.setQueryData(keys.document(doc.id), next)
      toast({ title: t('pages.saved'), tone: 'success' })
      onOpenChange(false)
    },
    onError: toastError,
    onSettled: () => void client.invalidateQueries({ queryKey: keys.documents() }),
  })
  const split = useMutation({
    mutationFn: () => api.documents.split(doc.id, rangesOf(cuts, count)),
    onSuccess: ({ ids }) => setCreated(ids),
    onError: toastError,
    onSettled: () => void client.invalidateQueries({ queryKey: keys.documents() }),
  })

  const ops = pageOps(edits)
  useUnsaved(open && !created && (ops.length > 0 || cuts.size > 0))
  const removed = ops.filter((o) => o.delete).length
  const edit = (n: number, next: Edit) => setEdits((e) => ({ ...e, [n]: { ...e[n], ...next } }))
  const parts = rangesOf(cuts, count)

  if (created) return <CreatedDialog doc={doc} ids={created} title={t('pages.splitDone', { count: created.length })} open={open} onOpenChange={onOpenChange} />
  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      size="lg"
      title={t('pages.title')}
      description={t(mode === 'edit' ? 'pages.editText' : 'pages.splitText')}
      footer={mode === 'edit' ? (
        <>
          <p className="min-w-40 flex-1 text-sm text-ink-2" aria-live="polite">{removed >= count ? t('pages.noneLeft') : removed > 0 ? t('pages.removing', { count: removed }) : ''}</p>
          <Button variant="primary" disabled={!ops.length || removed >= count} busy={apply.isPending} onClick={() => apply.mutate(ops)}>{t('save')}</Button>
        </>
      ) : (
        <>
          <p className="min-w-40 flex-1 text-sm text-ink-2" aria-live="polite">{cuts.size ? parts.map(([a, b]) => (a === b ? t('pages.one', { n: a }) : t('pages.range', { a, b }))).join(', ') : t('pages.noCut')}</p>
          <Button variant="primary" disabled={!cuts.size} busy={split.isPending} onClick={() => split.mutate()}>{t('pages.splitInto', { count: parts.length })}</Button>
        </>
      )}
    >
      {count > 1 && <Segmented className="mb-5 flex! w-full md:w-96" label={t('pages.title')} value={mode} onChange={setMode} options={[{ value: 'edit', label: t('pages.edit') }, { value: 'split', label: t('pages.split') }]} />}
      {failed && <Banner tone="danger">{t('viewer.failed')}</Banner>}
      <ol className={cn('flex flex-wrap justify-center gap-y-6', mode === 'edit' && 'gap-x-5')}>
        {Array.from({ length: failed ? 0 : count }, (_, i) => i + 1).map((n) => {
          const e = edits[n] ?? {}
          return (
            <Fragment key={n}>
              <li className="flex w-32 flex-col items-center gap-2 md:w-36">
                <div className={cn('grid aspect-square w-full place-items-center transition-opacity', mode === 'edit' && e.delete && 'opacity-30')}>
                  <PagePicture pdf={pdf} n={n} rotate={mode === 'edit' ? (e.rotate ?? 0) : 0} />
                </div>
                <span className={cn('num text-sm', mode === 'edit' && e.delete ? 'text-danger line-through' : 'text-ink-2')}>{n}</span>
                {mode === 'edit' && (
                  <div className="flex gap-1">
                    <IconButton label={t('pages.rotate', { n })} disabled={e.delete} onClick={() => edit(n, { rotate: ((e.rotate ?? 0) + 90) % 360 })}><RotateCwIcon /></IconButton>
                    <IconButton label={t(e.delete ? 'pages.keep' : 'pages.remove', { n })} active={e.delete} onClick={() => edit(n, { delete: !e.delete })}>{e.delete ? <UndoIcon /> : <Trash2Icon />}</IconButton>
                  </div>
                )}
              </li>
              {mode === 'split' && n < count && (
                <li className="flex w-9 justify-center self-stretch">
                  <button
                    type="button"
                    aria-pressed={cuts.has(n)}
                    aria-label={t('pages.cutAfter', { n })}
                    title={t('pages.cutAfter', { n })}
                    onClick={() => setCuts((c) => { const next = new Set(c); if (!next.delete(n)) next.add(n); return next })}
                    className={cn('group touch relative grid w-9 place-items-center rounded-sm', cuts.has(n) ? 'text-fox-text' : 'text-ink-3 hover:bg-hover hover:text-ink')}
                  >
                    <span aria-hidden className={cn('absolute inset-y-1 left-1/2 border-l-2 border-dashed', cuts.has(n) ? 'border-fox' : 'border-line group-hover:border-line-strong')} />
                    <span className={cn('relative grid size-8 place-items-center rounded-full', cuts.has(n) ? 'bg-fox text-on-fox' : 'bg-sheet')}><ScissorsIcon aria-hidden className="size-4" /></span>
                  </button>
                </li>
              )}
            </Fragment>
          )
        })}
      </ol>
    </Dialog>
  )
}

/** After splitting or merging: the new documents, and what should happen to the old one. */
export function CreatedDialog({ doc, ids, title, open, onOpenChange }: { doc: DocumentDetail; ids: string[]; title: string; open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('document')
  const { trash } = useDocumentActions()
  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      size="sm"
      title={title}
      description={t('created.text')}
      footer={
        <>
          <Button variant="quiet" onClick={() => { trash(doc.id); onOpenChange(false) }}>{t('created.trash')}</Button>
          <Button variant="primary" onClick={() => onOpenChange(false)}>{t('created.keep')}</Button>
        </>
      }
    >
      <p className="text-sm">
        {ids[0] && <Link to={ids.length === 1 ? '/documents/$documentId' : '/inbox'} params={{ documentId: ids[0] }} className="font-semibold text-fox-text hover:underline">{t(ids.length === 1 ? 'created.openOne' : 'created.openInbox')}</Link>}
      </p>
    </Dialog>
  )
}

function usePdf(url: string) {
  const [pdf, setPdf] = useState<PDFDocumentProxy | null>(null)
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    const task = openPdf(url)
    let gone = false
    task.promise.then((p) => !gone && setPdf(p), () => !gone && setFailed(true))
    return () => {
      gone = true
      void task.destroy()
    }
  }, [url])
  return { pdf, failed }
}

function PagePicture({ pdf, n, rotate }: { pdf: PDFDocumentProxy | null; n: number; rotate: number }) {
  const host = useRef<HTMLSpanElement>(null)
  const [ready, setReady] = useState(false)
  useEffect(() => {
    const el = host.current
    if (!el || !pdf) return
    let gone = false
    let stop = () => {}
    // Drawn when it comes into view: some documents have a hundred pages.
    const watch = new IntersectionObserver(([e]) => {
      if (!e?.isIntersecting) return
      watch.disconnect()
      void (async () => {
        const page = await pdf.getPage(n)
        if (gone) return
        const { canvas, task } = drawPage(page, 130)
        stop = () => task.cancel()
        await task.promise
        if (gone) return
        canvas.className = 'max-h-full max-w-full'
        el.replaceChildren(canvas)
        setReady(true)
      })().catch(() => undefined)
    }, { rootMargin: '200px' })
    watch.observe(el)
    return () => {
      gone = true
      watch.disconnect()
      stop()
    }
  }, [pdf, n])
  return (
    <span className="relative grid aspect-[1/1.41] h-full place-items-center bg-white shadow-card ring-1 ring-black/8 transition-transform duration-200 dark:brightness-90" style={{ transform: `rotate(${rotate}deg)${rotate % 180 ? ' scale(0.71)' : ''}` }}>
      <span ref={host} aria-hidden className="grid size-full place-items-center overflow-hidden" />
      {!ready && <Spinner className="absolute text-[#69736d]" />}
    </span>
  )
}
