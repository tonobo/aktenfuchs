import { useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type Ref } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { Banner, Button, Skeleton } from '@/ui'
import { findRanges, joinItems, segments, type TextItem } from './matches'
import { clampZoom } from './zoom'
import { drawPage, openPdf, TextLayer, type PDFDocumentProxy } from './pdf'
import './viewer.css'

const A4 = 842 / 595
const GAP = 16

export type PdfHandle = { goTo: (page: number) => void; next: (step: 1 | -1) => void }
export type PdfState = { page: number; pages: number; hits: number; hit: number }
type Hit = { page: number; index: number }

/** All pages below each other. Only those near the visible area are drawn. */
export function PdfView({ url, page: startPage = 1, terms, zoom, onZoom, onState, ref, className }: {
  url: string
  page?: number
  terms: readonly string[]
  /** 1 fits the width. */
  zoom: number
  onZoom: (zoom: number) => void
  onState: (state: PdfState) => void
  ref: Ref<PdfHandle>
  className?: string
}) {
  const { t } = useTranslation('document')
  const box = useRef<HTMLDivElement>(null)
  const [attempt, setAttempt] = useState(0)
  const [loaded, setLoaded] = useState<{ url: string; pdf: PDFDocumentProxy; ratio: number } | null>(null)
  const [failed, setFailed] = useState(false)
  const [width, setWidth] = useState(0)
  const [page, setPage] = useState(startPage)
  const [hits, setHits] = useState<Hit[]>([])
  const [current, setCurrent] = useState(0)
  /** Set while a hit waits for its page to be drawn. */
  const target = useRef<Hit | null>(null)
  const pdf = loaded?.pdf

  useEffect(() => {
    const task = openPdf(url)
    let gone = false
    void (async () => {
      try {
        const pdf = await task.promise
        const { width: w, height: h } = (await pdf.getPage(1)).getViewport({ scale: 1 })
        if (gone) return
        setLoaded({ url, pdf, ratio: h / w })
        setFailed(false)
      } catch {
        if (!gone) setFailed(true)
      }
    })()
    return () => {
      gone = true
      void task.destroy()
    }
  }, [url, attempt])

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const measure = () => setWidth(Math.min(el.clientWidth - (el.clientWidth < 600 ? 16 : 48), 1100))
    measure()
    const watch = new ResizeObserver(measure)
    watch.observe(el)
    return () => watch.disconnect()
  }, [])

  const goTo = useCallback((n: number) => {
    const el = box.current
    const sheet = el?.querySelector<HTMLElement>(`[data-page="${n}"]`)
    if (el && sheet) el.scrollTo({ top: sheet.offsetTop - GAP })
  }, [])

  // The page of the link, once the sheets have their size.
  const jumped = useRef('')
  useEffect(() => {
    if (!loaded || !width || jumped.current === `${loaded.url}#${startPage}`) return
    jumped.current = `${loaded.url}#${startPage}`
    if (startPage > 1) goTo(Math.min(startPage, loaded.pdf.numPages))
  }, [loaded, width, startPage, goTo])

  // Zooming keeps the middle of the visible area where it is.
  const before = useRef({ zoom, width })
  useLayoutEffect(() => {
    const el = box.current
    const factor = (zoom * width) / (before.current.zoom * before.current.width || 1)
    if (el && before.current.width && factor !== 1) {
      el.scrollTop = (el.scrollTop + el.clientHeight / 2) * factor - el.clientHeight / 2
      el.scrollLeft = (el.scrollLeft + el.clientWidth / 2) * factor - el.clientWidth / 2
    }
    before.current = { zoom, width }
  }, [zoom, width])

  // Words of the search in the whole document, page by page.
  const termKey = terms.join('\n')
  useEffect(() => {
    if (!pdf) return
    let gone = false
    void (async () => {
      const found: Hit[] = []
      if (termKey) {
        for (let n = 1; n <= pdf.numPages && !gone; n++) {
          const items = (await (await pdf.getPage(n)).getTextContent()).items.filter((i) => 'str' in i)
          findRanges(joinItems(items).text, termKey.split('\n')).forEach((_, index) => found.push({ page: n, index }))
        }
      }
      if (gone) return
      // Start at the page people came for, not at the first hit of the document.
      const first = Math.max(0, found.findIndex((h) => h.page >= startPage))
      target.current = found[first] ?? null
      setHits(found)
      setCurrent(first)
    })().catch(() => undefined)
    return () => {
      gone = true
    }
  }, [pdf, termKey, startPage])

  const showHit = useCallback((mark: HTMLElement) => {
    const el = box.current
    if (!el) return
    target.current = null
    const a = el.getBoundingClientRect()
    const b = mark.getBoundingClientRect()
    el.scrollTo({ top: el.scrollTop + b.top - a.top - el.clientHeight / 3, left: Math.max(0, el.scrollLeft + b.left - a.left - el.clientWidth / 2) })
  }, [])

  const hit = hits[current]
  useEffect(() => {
    if (!hit) return
    const mark = box.current?.querySelector<HTMLElement>(`[data-page="${hit.page}"] mark[data-hit="${hit.index}"]`)
    if (mark) return showHit(mark)
    // Not drawn yet: go to the page, and the page calls `showHit` when its text is there.
    target.current = hit
    goTo(hit.page)
  }, [hit, showHit, goTo])

  useImperativeHandle(ref, () => ({
    goTo,
    next: (step) => hits.length && setCurrent((c) => (c + step + hits.length) % hits.length),
  }), [goTo, hits.length])

  const pages = pdf?.numPages ?? 0
  const report = useRef(onState)
  useEffect(() => {
    report.current = onState
  })
  useEffect(() => report.current({ page: Math.min(page, pages || 1), pages, hits: hits.length, hit: hits.length ? current + 1 : 0 }), [page, pages, hits.length, current])

  const onScroll = () => {
    const el = box.current
    if (!el) return
    const middle = el.scrollTop + el.clientHeight / 3
    const sheets = [...el.querySelectorAll<HTMLElement>('[data-page]')]
    const at = sheets.findLast((s) => s.offsetTop <= middle)
    // At the very end the last page may never reach the middle.
    const n = el.scrollTop + el.clientHeight >= el.scrollHeight - 2 ? sheets.length : Number(at?.dataset.page ?? 1)
    setPage(n)
  }
  usePinch(box, zoom, onZoom)

  if (failed) return <div className="p-4"><Banner tone="danger" action={<Button size="sm" onClick={() => { setFailed(false); setAttempt((n) => n + 1) }}>{t('retry')}</Button>}>{t('viewer.failed')}</Banner></div>
  const w = Math.round(width * zoom)
  return (
    <div ref={box} onScroll={onScroll} tabIndex={0} role="region" aria-label={t('viewer.pages')} className={cn('relative overflow-auto overscroll-contain focus-visible:-outline-offset-2', className)}>
      <div className="mx-auto flex w-max min-w-full flex-col items-center" style={{ gap: GAP, padding: GAP / 2, paddingBlock: GAP }}>
        {!loaded && width > 0 && <span style={{ width: w, height: w * A4 }}><Skeleton className="size-full rounded-[0.25rem]" /></span>}
        {loaded && width > 0 && Array.from({ length: pages }, (_, i) => (
          <Sheet key={i} pdf={loaded.pdf} n={i + 1} width={w} ratio={loaded.ratio} root={box} terms={termKey} current={hit?.page === i + 1 ? hit.index : -1} target={target} onTarget={showHit} />
        ))}
      </div>
    </div>
  )
}

function Sheet({ pdf, n, width, ratio, root, terms, current, target, onTarget }: {
  pdf: PDFDocumentProxy
  n: number
  width: number
  ratio: number
  root: React.RefObject<HTMLDivElement | null>
  terms: string
  current: number
  target: React.RefObject<Hit | null>
  onTarget: (mark: HTMLElement) => void
}) {
  const { t } = useTranslation('document')
  const sheet = useRef<HTMLDivElement>(null)
  const drawing = useRef<HTMLDivElement>(null)
  const text = useRef<HTMLDivElement>(null)
  const [near, setNear] = useState(false)
  const [own, setOwn] = useState(ratio)
  const [layer, setLayer] = useState<{ items: TextItem[]; divs: HTMLElement[] } | null>(null)

  useEffect(() => {
    const el = sheet.current
    if (!el) return
    const watch = new IntersectionObserver(([e]) => setNear(e?.isIntersecting ?? false), { root: root.current, rootMargin: '80% 0px' })
    watch.observe(el)
    return () => watch.disconnect()
  }, [root])

  useEffect(() => {
    const host = drawing.current
    const over = text.current
    if (!near || !host || !over) return
    let gone = false
    let stop = () => {}
    void (async () => {
      const page = await pdf.getPage(n)
      if (gone) return
      const { canvas, task, viewport } = drawPage(page, width)
      stop = () => task.cancel()
      setOwn(viewport.height / viewport.width)
      canvas.className = 'size-full'
      canvas.setAttribute('aria-hidden', 'true')
      await task.promise
      if (gone) return
      // Swapped only now, so zooming shows the old picture instead of a flash.
      host.replaceChildren(canvas)
      const content = await page.getTextContent()
      if (gone) return
      over.replaceChildren()
      over.style.setProperty('--total-scale-factor', String(viewport.scale))
      const words = new TextLayer({ textContentSource: content, container: over, viewport })
      stop = () => words.cancel()
      await words.render()
      if (!gone) setLayer({ items: content.items.filter((i) => 'str' in i), divs: words.textDivs })
    })().catch(() => undefined) // Cancelled, or the page is broken: then it stays white.
    return () => {
      gone = true
      stop()
    }
  }, [pdf, n, width, near])

  // A page far away gives its memory back.
  useEffect(() => {
    if (near) return
    const timer = setTimeout(() => {
      drawing.current?.replaceChildren()
      text.current?.replaceChildren()
      setLayer(null)
    }, 4000)
    return () => clearTimeout(timer)
  }, [near])

  const ranges = useMemo(() => {
    const joined = joinItems(layer?.items ?? [])
    return { starts: joined.starts, found: findRanges(joined.text, terms ? terms.split('\n') : []) }
  }, [layer, terms])

  useEffect(() => {
    if (!layer) return
    layer.divs.forEach((div, i) => {
      const str = layer.items[i]?.str ?? ''
      const parts = segments(str, ranges.starts[i] ?? 0, ranges.found)
      if (!parts.some((p) => p.match !== undefined)) {
        if (div.firstElementChild) div.textContent = str
        return
      }
      div.replaceChildren(...parts.map((p) => {
        if (p.match === undefined) return p.text
        const mark = document.createElement('mark')
        mark.textContent = p.text
        mark.dataset.hit = String(p.match)
        return mark
      }))
    })
  }, [layer, ranges])

  useEffect(() => {
    const over = text.current
    if (!over || !layer) return
    over.querySelectorAll('mark[data-current]').forEach((m) => m.removeAttribute('data-current'))
    if (current < 0) return
    const marks = [...over.querySelectorAll<HTMLElement>(`mark[data-hit="${current}"]`)]
    marks.forEach((m) => m.setAttribute('data-current', ''))
    if (marks[0] && target.current?.page === n) onTarget(marks[0])
  }, [layer, ranges, current, n, target, onTarget])

  return (
    <div ref={sheet} data-page={n} role="group" aria-label={t('viewer.pageN', { n })} className="relative shrink-0 bg-white shadow-card ring-1 ring-black/8 dark:brightness-90" style={{ width, height: Math.round(width * own) }}>
      <div ref={drawing} className="absolute inset-0" />
      <div ref={text} className="pdf-text" />
    </div>
  )
}

/** Two fingers, or the wheel with Ctrl as trackpads send it. The new size is drawn when the fingers are lifted. */
function usePinch(box: React.RefObject<HTMLDivElement | null>, zoom: number, onZoom: (zoom: number) => void) {
  const latest = useRef({ zoom, onZoom })
  useEffect(() => {
    latest.current = { zoom, onZoom }
  })
  useEffect(() => {
    const el = box.current
    if (!el) return
    let start = 0
    let factor = 1
    const distance = ([a, b]: Touch[]) => (a && b ? Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY) : 0)
    const inner = () => el.firstElementChild as HTMLElement | null
    const begin = (e: TouchEvent) => {
      if (e.touches.length !== 2) return
      start = distance([...e.touches])
      factor = 1
    }
    const move = (e: TouchEvent) => {
      if (!start || e.touches.length !== 2) return
      e.preventDefault()
      factor = clampZoom(latest.current.zoom * (distance([...e.touches]) / start)) / latest.current.zoom
      const content = inner()
      if (!content) return
      content.style.transformOrigin = `${el.scrollLeft + el.clientWidth / 2}px ${el.scrollTop + el.clientHeight / 2}px`
      content.style.transform = `scale(${factor})`
    }
    const end = (e: TouchEvent) => {
      if (!start || e.touches.length > 1) return
      start = 0
      inner()?.style.removeProperty('transform')
      if (factor !== 1) latest.current.onZoom(clampZoom(latest.current.zoom * factor))
    }
    const wheel = (e: WheelEvent) => {
      if (!e.ctrlKey && !e.metaKey) return
      e.preventDefault()
      latest.current.onZoom(clampZoom(latest.current.zoom * Math.exp(-e.deltaY / 300)))
    }
    el.addEventListener('touchstart', begin, { passive: true })
    el.addEventListener('touchmove', move, { passive: false })
    el.addEventListener('touchend', end)
    el.addEventListener('touchcancel', end)
    el.addEventListener('wheel', wheel, { passive: false })
    return () => {
      el.removeEventListener('touchstart', begin)
      el.removeEventListener('touchmove', move)
      el.removeEventListener('touchend', end)
      el.removeEventListener('touchcancel', end)
      el.removeEventListener('wheel', wheel)
    }
  }, [box])
}
