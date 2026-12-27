import { describe, expect, it } from 'vitest'
import type { Deadline } from '@/api'
import { groupDeadlines, paymentsWithin } from './group'

const TODAY = '2026-12-28'
const item = (date: string, more: Partial<Deadline> = {}): Deadline => ({ id: date, documentId: 'd', documentTitle: 'x', tenantId: 't', kind: 'due', date, done: false, ...more })

describe('groupDeadlines', () => {
  it('sorts by day and splits at today, 7 and 30 days, across the new year', () => {
    const groups = groupDeadlines(['2027-01-28', '2027-01-04', '2026-12-28', '2026-12-27', '2027-01-27', '2027-01-05'].map((d) => item(d)), TODAY)
    expect(groups.map((g) => [g.key, g.items.map((i) => i.date)])).toEqual([
      ['overdue', ['2026-12-27']],
      ['week', ['2026-12-28', '2027-01-04']],
      ['month', ['2027-01-05', '2027-01-27']],
      ['later', ['2027-01-28']],
    ])
  })
  it('leaves empty groups out', () => expect(groupDeadlines([], TODAY)).toEqual([]))
})

describe('paymentsWithin', () => {
  it('sums open payments per currency without rounding noise', () => {
    const items = [
      item('2026-12-20', { amount: '0.10', currency: 'EUR' }),
      item('2026-12-30', { amount: '0.20', currency: 'EUR' }),
      item('2026-12-30', { amount: '5.00', currency: 'CHF' }),
      item('2026-12-31'),
      item('2026-12-30', { amount: '99.00', done: true }),
      item('2026-12-30', { amount: '99.00', kind: 'reminder' }),
      item('2027-06-01', { amount: '99.00' }),
    ]
    expect(paymentsWithin(items, 30, TODAY)).toEqual({ count: 4, sums: [{ currency: 'EUR', total: 0.3 }, { currency: 'CHF', total: 5 }] })
  })
})
