import type { Category, Correspondent, Document, Tag, Tenant } from '@/api'
import { localDay, type Format } from '@/lib/format'
import type { FilterSearch } from '@/router'
import type { Option } from '@/ui'

/** The part of the URL that narrows a list, without sorting. */
export type Filter = Omit<FilterSearch, 'sort' | 'dir'>
export const FILTER_KEYS = ['tag', 'correspondent', 'category', 'from', 'to', 'amountMin', 'amountMax', 'mime', 'shared', 'own', 'ai', 'source', 'status'] as const satisfies readonly (keyof Filter)[]

/** Removes every filter and keeps the rest of the search params, such as `q` and `view`. */
export const NO_FILTER: Record<(typeof FILTER_KEYS)[number], undefined> = {
  tag: undefined, correspondent: undefined, category: undefined, from: undefined, to: undefined, amountMin: undefined, amountMax: undefined,
  mime: undefined, shared: undefined, own: undefined, ai: undefined, source: undefined, status: undefined,
}

/** How many filters are on. A period or an amount counts once. */
export function countFilters(f: Filter): number {
  return [f.tag?.length, f.correspondent, f.category, f.from ?? f.to, f.amountMin ?? f.amountMax, f.mime, f.shared, f.own, f.ai, f.source, f.status].filter(Boolean).length
}

/** "1.234,50 €", "89,90" or "89.90" to the plain decimal the server takes; undefined for anything else. */
export function parseAmount(text: string): string | undefined {
  const s = text.replace(/[\s€$£]|EUR/gi, '')
  const m = /^(\d[\d.,]*?)(?:[.,](\d{1,2}))?$/.exec(s)
  if (!m) return undefined
  const [, whole = '', cents] = m
  // What is left must be plain digits or proper groups of three.
  if (!/^\d+$|^\d{1,3}([.,]\d{3})+$/.test(whole)) return undefined
  const digits = whole.replace(/[.,]/g, '').replace(/^0+(?=\d)/, '')
  return cents ? `${digits}.${cents}` : digits
}

export const PRESETS = ['thisMonth', 'lastMonth', 'thisYear', 'lastYear'] as const
export type Preset = (typeof PRESETS)[number]
type Range = { from?: string; to?: string }

export function presetRange(preset: Preset, now = new Date()): Required<Range> {
  const y = now.getFullYear()
  const m = now.getMonth()
  const day = (year: number, month: number, d: number) => localDay(0, new Date(year, month, d))
  switch (preset) {
    case 'thisMonth': return { from: day(y, m, 1), to: day(y, m + 1, 0) }
    case 'lastMonth': return { from: day(y, m - 1, 1), to: day(y, m, 0) }
    case 'thisYear': return { from: `${y}-01-01`, to: `${y}-12-31` }
    case 'lastYear': return { from: `${y - 1}-01-01`, to: `${y - 1}-12-31` }
  }
}

/** "2025", "November 2025" or both ends; `open` words the half-open cases. */
export function periodLabel({ from, to }: Range, f: Pick<Format, 'date' | 'month'>, open: { from: (date: string) => string; to: (date: string) => string }): string {
  if (from && to) {
    if (from === to) return f.date(from)
    const year = from.slice(0, 4)
    if (from === `${year}-01-01` && to === `${year}-12-31`) return year
    const [y = 0, m = 0] = from.split('-').map(Number)
    if (from.endsWith('-01') && to === localDay(0, new Date(y, m, 0))) return f.month(from)
    return `${f.date(from)} – ${f.date(to)}`
  }
  if (from) return open.from(f.date(from))
  return to ? open.to(f.date(to)) : ''
}

/** All the ways in, the most common first. */
export const SOURCES = ['mail', 'smtp', 'camera', 'escl', 'upload', 'share_target', 'watch', 'import'] as const satisfies readonly Document['source']['kind'][]
export type Source = (typeof SOURCES)[number]

export const MIME = { pdf: 'application/pdf', image: 'image/', mail: 'message/rfc822', office: 'application/vnd.' } as const
export type MimeKind = keyof typeof MIME
export const MIME_KINDS = Object.keys(MIME) as MimeKind[]
export const mimeKind = (mime: string | undefined) => MIME_KINDS.find((k) => MIME[k] === mime)

const fold = (s: string) => s.trim().toLowerCase()

/**
 * Senders and categories exist once per owner, but the server matches equal ones
 * across owners. So people see each name once; the counts are added up.
 */
export function mergeByName<T extends { id: string; name: string; documentCount?: number }>(items: readonly T[], keyOf: (x: T) => string = (x) => x.name, selected?: string): T[] {
  const out = new Map<string, T>()
  for (const x of items) {
    const key = fold(keyOf(x))
    const known = out.get(key)
    // Whatever is in the URL must stay the one that is shown.
    if (!known) out.set(key, x)
    else out.set(key, { ...known, id: x.id === selected ? x.id : known.id, documentCount: (known.documentCount ?? 0) + (x.documentCount ?? 0) })
  }
  return [...out.values()]
}

const byLabel = (a: Option, b: Option) => a.label.localeCompare(b.label)

export const correspondentOptions = (items: readonly Correspondent[], selected?: string): Option[] =>
  mergeByName(items, undefined, selected).map((c) => ({ value: c.id, label: c.name, hint: c.documentCount || undefined })).sort(byLabel)

export const categoryOptions = (items: readonly Category[], name: (c: Category) => string, selected?: string): Option[] =>
  mergeByName(items, (c) => c.key ?? c.name, selected).map((c) => ({ value: c.id, label: name(c), color: c.color })).sort(byLabel)

/** A tag means one owner's tag. The owner is only named where two tags look the same. */
export function tagOptions(items: readonly Tag[], tenants: readonly Pick<Tenant, 'id' | 'name'>[]): Option[] {
  const names = new Map<string, number>()
  for (const t of items) names.set(fold(t.name), (names.get(fold(t.name)) ?? 0) + 1)
  return items
    .map((t) => ({ value: t.id, label: t.name, color: t.color, hint: (names.get(fold(t.name)) ?? 0) > 1 ? tenants.find((x) => x.id === t.tenantId)?.name : t.documentCount || undefined }))
    .sort(byLabel)
}
