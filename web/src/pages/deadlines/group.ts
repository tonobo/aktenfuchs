import type { Deadline } from '@/api'
import { daysUntil } from '@/lib/format'

export type GroupKey = 'overdue' | 'week' | 'month' | 'later'
export type Group = { key: GroupKey; items: Deadline[] }

const ORDER: GroupKey[] = ['overdue', 'week', 'month', 'later']
const groupOf = (days: number): GroupKey => (days < 0 ? 'overdue' : days <= 7 ? 'week' : days <= 30 ? 'month' : 'later')

/** Open deadlines by how soon they matter. Empty groups are left out. */
export function groupDeadlines(items: readonly Deadline[], today?: string): Group[] {
  const sorted = [...items].sort((a, b) => a.date.localeCompare(b.date) || a.documentTitle.localeCompare(b.documentTitle))
  return ORDER.flatMap((key) => {
    const found = sorted.filter((d) => groupOf(daysUntil(d.date, today)) === key)
    return found.length ? [{ key, items: found }] : []
  })
}

/** What has to be paid up to `days` from now, overdue included, one sum per currency. */
export function paymentsWithin(items: readonly Deadline[], days: number, today?: string): { count: number; sums: { currency: string; total: number }[] } {
  const due = items.filter((d) => d.kind === 'due' && !d.done && daysUntil(d.date, today) <= days)
  const cents = new Map<string, number>()
  for (const d of due) {
    if (d.amount === undefined) continue
    const currency = d.currency ?? 'EUR'
    // Whole cents, so that sums do not pick up rounding noise.
    cents.set(currency, (cents.get(currency) ?? 0) + Math.round(Number(d.amount) * 100))
  }
  return { count: due.length, sums: [...cents].map(([currency, c]) => ({ currency, total: c / 100 })) }
}
