import type { Stats } from '@/api'
import { localDay } from '@/lib/format'

// ----- period -----

export type Preset = 'last12' | 'thisYear' | 'lastYear' | 'custom'
export type Period = { from: string; to: string; preset: Preset }

const pad = (n: number) => String(n).padStart(2, '0')
/** `YYYY-MM` moved by whole months. */
export function addMonths(month: string, by: number): string {
  const n = Number(month.slice(0, 4)) * 12 + Number(month.slice(5, 7)) - 1 + by
  return `${Math.floor(n / 12)}-${pad((n % 12) + 1)}`
}
export const lastDayOf = (month: string) => `${month}-${pad(new Date(Number(month.slice(0, 4)), Number(month.slice(5, 7)), 0).getDate())}`

export function presetRange(preset: Exclude<Preset, 'custom'>, today = localDay()): { from: string; to: string } {
  const year = Number(today.slice(0, 4))
  if (preset === 'thisYear') return { from: `${year}-01-01`, to: `${year}-12-31` }
  if (preset === 'lastYear') return { from: `${year - 1}-01-01`, to: `${year - 1}-12-31` }
  return { from: `${addMonths(today.slice(0, 7), -11)}-01`, to: lastDayOf(today.slice(0, 7)) }
}

const DAY = /^\d{4}-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$/
/** The period of the URL. Nothing or nonsense there means the last twelve months. */
export function readPeriod(search: { from?: string; to?: string }, today = localDay()): Period {
  const { from, to } = search
  if (!from || !to || !DAY.test(from) || !DAY.test(to) || from > to) return { ...presetRange('last12', today), preset: 'last12' }
  const preset = (['last12', 'thisYear', 'lastYear'] as const).find((p) => {
    const r = presetRange(p, today)
    return r.from === from && r.to === to
  })
  return { from, to, preset: preset ?? 'custom' }
}

// ----- columns over time -----

/** One column: a month, or a year when there are too many months to tell apart. */
export type Bucket = { key: string; unit: 'month' | 'year'; from: string; to: string; value: number }
const MAX_MONTHS = 36

/** Fills gaps with zero and cuts the first and last bucket to the period. `scale` 100 adds up cents. */
export function toBuckets(rows: readonly { month: string; value: number }[], period: { from: string; to: string }, scale = 1): Bucket[] {
  const months: string[] = []
  for (let m = period.from.slice(0, 7); m <= period.to.slice(0, 7) && months.length < 1200; m = addMonths(m, 1)) months.push(m)
  const unit = months.length > MAX_MONTHS ? 'year' : 'month'
  const sums = new Map<string, number>()
  for (const r of rows) {
    const key = unit === 'year' ? r.month.slice(0, 4) : r.month.slice(0, 7)
    sums.set(key, (sums.get(key) ?? 0) + Math.round(r.value * scale))
  }
  const names = unit === 'year' ? [...new Set(months.map((m) => m.slice(0, 4)))] : months
  return names.map((key) => {
    const from = unit === 'year' ? `${key}-01-01` : `${key}-01`
    const to = unit === 'year' ? `${key}-12-31` : lastDayOf(key)
    return { key, unit, from: from < period.from ? period.from : from, to: to > period.to ? period.to : to, value: (sums.get(key) ?? 0) / scale }
  })
}

/** Average over the buckets that have begun: months in the future would pull it down. */
export function average(buckets: readonly Bucket[], today = localDay()): number {
  const past = buckets.filter((b) => b.from <= today)
  return past.length ? past.reduce((n, b) => n + b.value, 0) / past.length : 0
}

/** Round axis values around the data, zero included. */
export function niceTicks(min: number, max: number, count = 4, steps: readonly number[] = [1, 2, 2.5, 5, 10]): number[] {
  const low = Math.min(0, min)
  const high = Math.max(0, max)
  if (high === low) return [0, 1]
  const rough = (high - low) / count
  const power = 10 ** Math.floor(Math.log10(rough))
  const step = (steps.find((s) => s * power >= rough) ?? 10) * power
  const ticks: number[] = []
  for (let i = Math.floor(low / step); i * step < high + step; i++) ticks.push(Number((i * step).toPrecision(12)))
  return ticks
}

/** Whole numbers only, for counts. */
export const countTicks = (max: number) => (max < 4 ? Array.from({ length: Math.max(max, 1) + 1 }, (_, i) => i) : niceTicks(0, max, 4, [1, 2, 5, 10]))

// ----- money -----

/** Currencies of all sums, the one with the largest total first. */
export function currenciesOf(stats: Pick<Stats, 'spendPerMonth' | 'spendByCategory' | 'spendByCorrespondent'>): string[] {
  const totals = new Map<string, number>()
  for (const r of stats.spendByCategory) totals.set(r.currency, (totals.get(r.currency) ?? 0) + Math.abs(Number(r.total)))
  for (const r of [...stats.spendPerMonth, ...stats.spendByCorrespondent]) if (Number(r.total) !== 0 && !totals.has(r.currency)) totals.set(r.currency, 0)
  return [...totals].sort((a, b) => b[1] - a[1]).map(([c]) => c)
}

export const sum = (values: readonly number[]) => Math.round(values.reduce((n, v) => n + v * 100, 0)) / 100

type Ranked = { key: string; id: string | null; name: string; value: number; rawKey?: string | null }
type Compared = Omit<Ranked, 'value'> & { total: string; before: string }
/**
 * Puts the year before next to the bars of this one. What was only there back then
 * follows at the end, without a bar and without a way to documents.
 */
export function withBefore(rows: readonly Ranked[], compared: readonly Compared[], note: (now: number, before: number) => string): (Ranked & { before?: number; note?: string; fixed?: boolean })[] {
  if (!compared.length) return [...rows]
  const byKey = new Map(compared.map((c) => [c.key, c]))
  const known = new Set(rows.map((r) => r.key))
  return [
    ...rows.map((r) => {
      const c = byKey.get(r.key)
      return { ...r, before: Number(c?.before ?? 0), note: note(Number(c?.total ?? 0), Number(c?.before ?? 0)) }
    }),
    ...compared.filter((c) => !known.has(c.key) && Number(c.before) > 0).map(({ key, id, name, rawKey, before }) => ({ key, id, name, rawKey, value: 0, before: Number(before), note: note(0, Number(before)), fixed: true })),
  ]
}

export type ModelUsage = { provider: string; model: string; tokens: number; pages: number; cost: number }
/** Usage per model over the whole period, the most expensive first. */
export function usageByModel(rows: Stats['ai']): ModelUsage[] {
  const all = new Map<string, ModelUsage>()
  for (const r of rows) {
    const key = `${r.provider}/${r.model}`
    const m = all.get(key) ?? { provider: r.provider, model: r.model, tokens: 0, pages: 0, cost: 0 }
    all.set(key, { ...m, tokens: m.tokens + r.tokens, pages: m.pages + r.pages, cost: m.cost + Number(r.cost) })
  }
  return [...all.values()].sort((a, b) => b.cost - a.cost || b.tokens - a.tokens)
}

// ----- from a bar to its documents -----

/** The bar for documents without a category or sender. The archive has no filter for them. */
export const isUnassigned = (row: { id: string | null; key?: string | null; name: string }) => row.id === null && !row.key && row.name === '–'

type Named = { id: string; name: string; key?: string | null }
/** An entry with the name of the bar. The archive filters by id, and the id of one stands for all of the same name. */
export const matchingId = (row: { key?: string | null; name: string }, all: readonly Named[]): string | undefined =>
  all.find((x) => (row.key ? x.key === row.key : x.name === row.name))?.id

// ----- time -----

/** "3 Stunden", "2 Tage": how long something took, as people say it. */
export function waited(seconds: number, lang: string): string {
  const [unit, size] = seconds >= 36 * 3600 ? (['day', 86_400] as const) : seconds >= 90 * 60 ? (['hour', 3600] as const) : (['minute', 60] as const)
  return new Intl.NumberFormat(lang.startsWith('en') ? 'en-GB' : 'de-DE', { style: 'unit', unit, unitDisplay: 'long', maximumFractionDigits: 0 }).format(Math.max(1, Math.round(seconds / size)))
}
