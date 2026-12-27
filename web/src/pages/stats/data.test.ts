import { describe, expect, it } from 'vitest'
import { addMonths, average, countTicks, currenciesOf, matchingId, niceTicks, presetRange, readPeriod, toBuckets, usageByModel, waited } from './data'

const TODAY = '2026-12-26'

describe('period', () => {
  it('moves months across years', () => {
    expect(addMonths('2026-01', -1)).toBe('2025-12')
    expect(addMonths('2026-12', 1)).toBe('2027-01')
    expect(addMonths('2026-03', -27)).toBe('2023-12')
  })
  it('covers twelve whole months by default', () => {
    expect(presetRange('last12', TODAY)).toEqual({ from: '2026-01-01', to: '2026-12-31' })
    expect(presetRange('last12', '2027-02-03')).toEqual({ from: '2026-03-01', to: '2027-02-28' })
  })
  it('recognises presets in the URL and ignores nonsense', () => {
    expect(readPeriod({ from: '2025-01-01', to: '2025-12-31' }, TODAY).preset).toBe('lastYear')
    expect(readPeriod({ from: '2025-02-01', to: '2025-12-31' }, TODAY).preset).toBe('custom')
    for (const s of [{}, { from: '2025-01-01' }, { from: 'x', to: 'y' }, { from: '2026-02-01', to: '2026-01-01' }, { from: '2026-13-01', to: '2027-01-01' }])
      expect(readPeriod(s, TODAY).preset).toBe('last12')
  })
})

describe('toBuckets', () => {
  it('fills gaps and cuts the ends to the period', () => {
    const b = toBuckets([{ month: '2026-02', value: 0.1 }, { month: '2026-02', value: 0.2 }], { from: '2026-01-15', to: '2026-03-10' }, 100)
    expect(b.map((x) => [x.key, x.from, x.to, x.value])).toEqual([
      ['2026-01', '2026-01-15', '2026-01-31', 0],
      ['2026-02', '2026-02-01', '2026-02-28', 0.3],
      ['2026-03', '2026-03-01', '2026-03-10', 0],
    ])
  })
  it('switches to years when months would be too thin', () => {
    const b = toBuckets([{ month: '2020-02', value: 1 }, { month: '2020-11', value: 2 }], { from: '2020-01-01', to: '2026-12-31' })
    expect(b).toHaveLength(7)
    expect(b[0]).toEqual({ key: '2020', unit: 'year', from: '2020-01-01', to: '2020-12-31', value: 3 })
  })
  it('leaves future months out of the average', () => {
    const b = toBuckets([{ month: '2026-01', value: 10 }, { month: '2026-02', value: 20 }], { from: '2026-01-01', to: '2026-12-31' })
    expect(average(b, '2026-02-10')).toBe(15)
  })
})

describe('ticks', () => {
  it('uses round steps and includes zero and the maximum', () => {
    expect(niceTicks(0, 870)).toEqual([0, 250, 500, 750, 1000])
    expect(niceTicks(0, 0.55)).toEqual([0, 0.2, 0.4, 0.6])
    expect(niceTicks(-120, 300)).toEqual([-200, 0, 200, 400])
    expect(niceTicks(0, 0)).toEqual([0, 1])
  })
  it('counts in whole numbers', () => {
    for (const max of [0, 1, 2, 3, 7, 130]) {
      const t = countTicks(max)
      expect(t.every(Number.isInteger)).toBe(true)
      expect(new Set(t.slice(1).map((v, i) => v - (t[i] ?? 0))).size).toBe(1)
      expect(t.at(-1)).toBeGreaterThanOrEqual(max)
    }
  })
})

it('puts the main currency first', () => {
  const row = (currency: string, total: string) => ({ id: null, categoryName: 'x', key: null, total, currency })
  expect(currenciesOf({ spendByCategory: [row('CHF', '5'), row('EUR', '3'), row('EUR', '4')], spendPerMonth: [{ month: '2026-01', total: '1', currency: 'GBP' }, { month: '2026-01', total: '0.00', currency: 'USD' }], spendByCorrespondent: [] })).toEqual(['EUR', 'CHF', 'GBP'])
})

it('adds up usage per model', () => {
  const row = { month: '2026-01', provider: 'hetzner', model: 'a', tokens: 5, pages: 0, cost: '0.10' }
  expect(usageByModel([row, { ...row, month: '2026-02' }, { ...row, model: 'b', cost: '9' }]).map((m) => [m.model, m.tokens, m.cost])).toEqual([['b', 5, 9], ['a', 10, 0.2]])
})

it('finds a category by key for each owner and own ones by name', () => {
  const all = [
    { id: '1', tenantId: 'a', key: 'water', name: 'Wasser' },
    { id: '2', tenantId: 'b', key: 'water', name: 'Water' },
    { id: '3', tenantId: 'a', key: null, name: 'Garten' },
  ]
  expect(matchingId({ key: 'water', name: 'x' }, all)).toBe('1')
  expect(matchingId({ key: null, name: 'Garten' }, all)).toBe('3')
  expect(matchingId({ key: null, name: 'Weg' }, all)).toBeUndefined()
})

it('says how long something waited in the unit people would use', () => {
  expect(waited(20, 'de')).toBe('1 Minute')
  expect(waited(19 * 3600, 'de')).toBe('19 Stunden')
  expect(waited(3 * 86_400, 'en')).toBe('3 days')
})
