import { ChartColumnIcon, TableIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { Button, IconButton, Section, Table, type Column } from '@/ui'
import './charts.css'

export type Tone = 'money' | 'count'
const toneStyle = (tone: Tone) => ({ '--tone': `var(--chart-${tone})` }) as CSSProperties

/** A chart with its heading and the same numbers as a table, one tap away. */
export function Figure<Row>({ title, description, table, children, className }: {
  title: string
  description?: ReactNode
  table: { columns: Column<Row>[]; rows: readonly Row[]; rowKey: (row: Row) => string }
  children: ReactNode
  className?: string
}) {
  const { t } = useTranslation('stats')
  const [asTable, setAsTable] = useState(false)
  return (
    <Section
      title={title}
      description={description}
      className={cn('min-w-0', className)}
      action={
        <IconButton label={t(asTable ? 'showChart' : 'showTable', { title })} active={asTable} onClick={() => setAsTable(!asTable)} className="-mt-1.5">
          {asTable ? <ChartColumnIcon /> : <TableIcon />}
        </IconButton>
      }
    >
      {asTable ? <div className="max-h-[26rem] overflow-y-auto"><Table caption={title} {...table} /></div> : children}
    </Section>
  )
}

/** Charts are drawn at their real width, so that text keeps its size on phones. */
function useWidth(fallback: number) {
  const [width, setWidth] = useState(fallback)
  const ref = useCallback((el: HTMLElement | null) => {
    if (!el) return
    // At once, or a phone shows a chart that is too wide for a moment.
    if (el.clientWidth > 0) setWidth(el.clientWidth)
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(([entry]) => entry && entry.contentRect.width > 0 && setWidth(Math.round(entry.contentRect.width)))
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  return [ref, width] as const
}

export type ColumnItem = { key: string; value: number; /** Under the axis. */ short: string; /** Second line under the axis, where a year begins. */ group?: string; /** In the tooltip. */ long: string; /** One more line there. */ note?: string }

const TOP = 14
const BOTTOM = 42
const MAX_BAR = 24

/**
 * Columns over time. Pointing shows a value, a click opens the documents. On touch
 * screens the first tap shows the value together with a button. One tab stop; the
 * arrow keys move between columns.
 */
export function Columns({ items, ticks, tone, label, format, formatTick, reference, onOpen, height = 240 }: {
  items: ColumnItem[]
  ticks: number[]
  tone: Tone
  label: string
  format: (value: number) => string
  formatTick: (value: number) => string
  /** A dashed line, explained by a `ReferenceKey` near the chart. */
  reference?: number
  onOpen?: (key: string) => void
  height?: number
}) {
  const { t } = useTranslation('stats')
  const [box, width] = useWidth(640)
  const [active, setActive] = useState<{ index: number; pinned: boolean } | null>(null)
  const [stop, setStop] = useState(items.length - 1)
  const touch = useRef(false)
  const root = useRef<HTMLDivElement>(null)
  const pinned = active?.pinned ?? false

  useEffect(() => {
    if (!pinned) return
    const close = (e: PointerEvent) => !root.current?.contains(e.target as Node) && setActive(null)
    document.addEventListener('pointerdown', close)
    return () => document.removeEventListener('pointerdown', close)
  }, [pinned])

  const low = ticks[0] ?? 0
  const high = ticks.at(-1) ?? 1
  const y = (v: number) => TOP + ((high - v) / (high - low)) * (height - TOP - BOTTOM)
  // Digits of this typeface are about 7 px wide at 12 px.
  const left = Math.max(...ticks.map((v) => formatTick(v).length)) * 7 + 10
  const slot = Math.max(1, (width - left) / Math.max(items.length, 1))
  const bar = Math.max(2, Math.min(MAX_BAR, slot - 2, slot * 0.62))
  const every = Math.max(1, Math.ceil(34 / slot))
  const x = (i: number) => left + slot * (i + 0.5)

  const move = (e: KeyboardEvent, i: number) => {
    const to = { ArrowLeft: i - 1, ArrowRight: i + 1, Home: 0, End: items.length - 1 }[e.key]
    if (e.key === 'Escape') return setActive(null)
    if ((e.key === 'Enter' || e.key === ' ') && onOpen && items[i]?.value) {
      e.preventDefault()
      return onOpen(items[i].key)
    }
    if (to === undefined || !items[to]) return
    e.preventDefault()
    setStop(to)
    const svg = e.currentTarget.parentElement
    svg?.querySelector<SVGGElement>(`[data-index="${to}"]`)?.focus()
  }

  const shown = active && items[active.index]
  return (
    <div ref={root} className="relative" style={toneStyle(tone)} onPointerLeave={() => !pinned && setActive(null)}>
      {/* Until it is measured the drawing may be wider than a phone; it must not widen the page. */}
      <div ref={box} className="overflow-hidden [contain:inline-size]">
        <svg width={width} height={height} role="group" aria-label={label} className={cn('block text-xs select-none', active && 'chart-has-active')}>
          {ticks.map((v) => (
            <g key={v} aria-hidden>
              <line x1={left} x2={width} y1={y(v)} y2={y(v)} stroke={v === 0 ? 'var(--c-line-strong)' : 'var(--c-line)'} strokeOpacity={v === 0 ? 0.6 : 1} />
              <text x={left - 8} y={y(v)} dy="0.35em" textAnchor="end" className="num fill-ink-2">{formatTick(v)}</text>
            </g>
          ))}
          {items.map((item, i) => {
            const labelled = i % every === 0
            return (
              <g
                key={item.key}
                data-index={i}
                role={onOpen && item.value ? 'link' : 'img'}
                tabIndex={i === Math.min(stop, items.length - 1) ? 0 : -1}
                aria-label={`${item.long}: ${format(item.value)}${item.note ? `, ${item.note}` : ''}`}
                className={cn('chart-hit', onOpen && item.value !== 0 && 'cursor-pointer')}
                onPointerDown={(e) => { touch.current = e.pointerType === 'touch' }}
                onPointerEnter={(e) => e.pointerType !== 'touch' && setActive({ index: i, pinned: false })}
                onFocus={() => {
                  setStop(i)
                  if (!touch.current) setActive({ index: i, pinned: false })
                }}
                onBlur={() => setActive((a) => (a?.pinned ? a : null))}
                onKeyDown={(e) => { touch.current = false; move(e, i) }}
                onClick={() => {
                  if (touch.current) setActive({ index: i, pinned: true })
                  else if (item.value) onOpen?.(item.key)
                }}
              >
                <rect x={x(i) - slot / 2} y={0} width={slot} height={height} fill="transparent" />
                <path d={column(x(i) - bar / 2, bar, y(0), y(item.value))} className={cn('chart-bar', active?.index === i && 'is-active')} />
                <rect x={x(i) - bar / 2 - 4} y={2} width={bar + 8} height={height - BOTTOM + 2} rx={6} fill="none" stroke="transparent" strokeWidth={2} className="chart-focus" />
                <text aria-hidden x={x(i)} y={height - BOTTOM + 18} textAnchor="middle" className={active?.index === i ? 'fill-ink font-semibold' : 'fill-ink-2'}>{labelled ? item.short : ''}</text>
                {item.group && <text aria-hidden x={x(i)} y={height - BOTTOM + 34} textAnchor="middle" className="num fill-ink-2">{item.group}</text>}
              </g>
            )
          })}
          {reference !== undefined && <line aria-hidden pointerEvents="none" x1={left} x2={width} y1={y(reference)} y2={y(reference)} stroke="var(--c-ink-2)" strokeWidth={1.5} strokeDasharray="6 4" />}
        </svg>
      </div>
      {shown && (
        <div
          role={pinned ? 'group' : undefined}
          aria-label={pinned ? shown.long : undefined}
          aria-hidden={!pinned}
          className={cn('absolute top-0 z-10 flex w-max max-w-[14rem] flex-col gap-0.5 rounded-md bg-card px-3 py-2 text-sm shadow-float', !pinned && 'pointer-events-none')}
          style={tooltipPosition(x(active.index), width)}
        >
          <strong className="text-base">{format(shown.value)}</strong>
          <span className="text-ink-2">{shown.long}</span>
          {shown.note && <span className="text-ink-2">{shown.note}</span>}
          {pinned && onOpen && shown.value !== 0 && <Button size="sm" className="mt-1.5" onClick={() => onOpen(shown.key)}>{t('openDocuments')}</Button>}
        </div>
      )}
    </div>
  )
}

/** Explains the dashed line. On the line itself, a label would lie over the columns. */
export function ReferenceKey({ children }: { children: ReactNode }) {
  return (
    <span className="inline-flex items-center gap-2 text-sm text-ink-2">
      <svg aria-hidden width={22} height={2} className="shrink-0"><line x2={22} y1={1} y2={1} stroke="currentColor" strokeWidth={1.5} strokeDasharray="6 2" /></svg>
      {children}
    </span>
  )
}

/** Beside the column and never over it: on the side with more room. */
const tooltipPosition = (x: number, width: number): CSSProperties => (x > width / 2 ? { right: width - x + MAX_BAR / 2 + 8 } : { left: x + MAX_BAR / 2 + 8 })

/** A column with a rounded data end and a square foot, upwards or downwards. */
function column(x: number, w: number, base: number, end: number): string {
  const h = Math.abs(base - end)
  if (h < 0.5) return ''
  const r = Math.min(4, w / 2, h)
  const s = end < base ? 1 : -1
  return `M${x},${base}V${end + s * r}Q${x},${end} ${x + r},${end}H${x + w - r}Q${x + w},${end} ${x + w},${end + s * r}V${base}Z`
}

/** `fixed`: nothing opens behind this bar. `before` is marked on it, and `note` says it in words. */
export type RankItem = { key: string; name: string; value: number; fixed?: boolean; before?: number; note?: string }

/** Explains the mark of `before`. */
export function BeforeKey({ children }: { children: ReactNode }) {
  return (
    <span className="inline-flex items-center gap-2 text-sm text-ink-2">
      <svg aria-hidden width={4} height={16} className="shrink-0"><rect x={1} width={2} height={16} className="fill-ink" /></svg>
      {children}
    </span>
  )
}

/** Bars from the largest to the smallest, each with its name and value. */
export function RankedBars({ items, tone, label, format, onOpen, limit = 8 }: { items: RankItem[]; tone: Tone; label: string; format: (value: number) => string; onOpen?: (item: RankItem) => void; limit?: number }) {
  const { t } = useTranslation('stats')
  const [all, setAll] = useState(false)
  const max = Math.max(...items.flatMap((i) => [i.value, i.before ?? 0]), 0)
  // One hidden row is not worth a button.
  const cut = !all && items.length > limit + 1
  return (
    <div style={toneStyle(tone)}>
      <ul aria-label={label} className="-mx-2 flex flex-col">
        {(cut ? items.slice(0, limit) : items).map((i) => {
          const row = (
            <>
              <span className="min-w-0 text-sm">
                <span className="block truncate font-medium">{i.name}</span>
                {i.note && <span className="num block truncate text-xs text-ink-2">{i.note}</span>}
              </span>
              <span className="num order-2 text-right text-sm font-semibold whitespace-nowrap sm:order-3">{format(i.value)}</span>
              <svg aria-hidden width="100%" height={16} className="order-3 col-span-2 block overflow-visible sm:order-2 sm:col-span-1">
                <svg y={2} width="100%" height={12}><Bar share={max ? Math.max(0, i.value) / max : 0} /></svg>
                {max > 0 && i.before !== undefined && i.before > 0 && (
                  // The gap around the mark keeps it visible on the bar.
                  <svg x={`${(i.before / max) * 100}%`} className="overflow-visible"><rect x={-3} width={4} height={16} className="fill-sheet" /><rect x={-2} width={2} height={16} className="fill-ink" /></svg>
                )}
              </svg>
            </>
          )
          const cls = 'grid w-full grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1.5 rounded-sm px-2 py-2 text-left sm:min-h-10 sm:grid-cols-[minmax(7rem,38%)_minmax(0,1fr)_minmax(5rem,auto)]'
          return (
            <li key={i.key}>
              {onOpen && !i.fixed ? <button type="button" onClick={() => onOpen(i)} className={cn(cls, 'transition-colors duration-150 hover:bg-hover active:bg-press')}>{row}</button> : <div className={cls}>{row}</div>}
            </li>
          )
        })}
      </ul>
      {cut && <Button variant="quiet" size="sm" className="mt-1 -ml-3" onClick={() => setAll(true)}>{t('showAll', { count: items.length })}</Button>}
    </div>
  )
}

/** Square at the start, rounded at the end. The clip hides the rounded start. */
function Bar({ share }: { share: number }) {
  if (!share) return null
  const w = `${Math.max(share * 100, 0.8)}%`
  return (
    <>
      <rect width={w} height={12} rx={4} className="chart-bar" />
      <rect width={4} height={12} className="chart-bar" />
    </>
  )
}
