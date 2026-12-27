import { describe, expect, it } from 'vitest'
import { createFormat } from '@/lib/format'
import { categoryOptions, correspondentOptions, countFilters, parseAmount, periodLabel, presetRange, tagOptions } from './model'

it.each([
  ['89,90', '89.90'], ['89.90', '89.90'], ['1.234,50 €', '1234.50'], ['1,234.50', '1234.50'], ['1.234', '1234'], ['1234', '1234'], ['0,5', '0.5'], ['007', '7'],
  ['', undefined], ['abc', undefined], ['-5', undefined], ['12.34.56', undefined], ['1.23.456', undefined],
])('reads the amount %s as %s', (text, expected) => expect(parseAmount(text)).toBe(expected))

it('counts a range as one filter', () => {
  expect(countFilters({})).toBe(0)
  expect(countFilters({ tag: ['a', 'b'], from: '2025-01-01', to: '2025-12-31', amountMax: '5', ai: 'none' })).toBe(4)
})

describe('periods', () => {
  const f = createFormat('de')
  const open = { from: (d: string) => `ab ${d}`, to: (d: string) => `bis ${d}` }
  it('covers whole months and years', () => {
    const now = new Date(2026, 0, 31)
    expect(presetRange('lastMonth', now)).toEqual({ from: '2025-12-01', to: '2025-12-31' })
    expect(presetRange('thisMonth', new Date(2028, 1, 9))).toEqual({ from: '2028-02-01', to: '2028-02-29' })
    expect(presetRange('lastYear', now)).toEqual({ from: '2025-01-01', to: '2025-12-31' })
  })
  it('names them like people do', () => {
    expect(periodLabel({ from: '2025-01-01', to: '2025-12-31' }, f, open)).toBe('2025')
    expect(periodLabel({ from: '2025-02-01', to: '2025-02-28' }, f, open)).toBe('Februar 2025')
    expect(periodLabel({ from: '2025-02-03' }, f, open)).toBe('ab 3. Feb. 2025')
    expect(periodLabel({ from: '2025-02-03', to: '2025-02-10' }, f, open)).toBe('3. Feb. 2025 – 10. Feb. 2025')
  })
})

describe('options', () => {
  const sender = (id: string, tenantId: string, name: string, documentCount: number) => ({ id, tenantId, name, documentCount, aliases: [], emailDomains: [], ibans: [] })
  it('lists the same sender of two owners once and keeps the chosen id', () => {
    const items = [sender('1', 'a', 'Stadtwerke', 2), sender('2', 'b', 'stadtwerke', 3)]
    expect(correspondentOptions(items)).toEqual([{ value: '1', label: 'Stadtwerke', hint: 5 }])
    expect(correspondentOptions(items, '2')[0]?.value).toBe('2')
  })
  it('merges built-in categories by key', () => {
    const c = (id: string, tenantId: string) => ({ id, tenantId, key: 'tax', name: 'Steuer', color: '#000' })
    expect(categoryOptions([c('1', 'a'), c('2', 'b')], (x) => x.name)).toHaveLength(1)
  })
  it('names the owner only for tags that look the same', () => {
    const t = (id: string, tenantId: string, name: string) => ({ id, tenantId, name, color: '#000', parentId: null })
    const hints = tagOptions([t('1', 'a', 'Auto'), t('2', 'b', 'Auto'), t('3', 'a', 'Arzt')], [{ id: 'a', name: 'Mara' }, { id: 'b', name: 'Lotte' }]).map((o) => o.hint)
    expect(hints).toEqual([undefined, 'Mara', 'Lotte'])
  })
})
