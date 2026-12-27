import { describe, expect, it } from 'vitest'
import { createFormat, daysUntil, localDay } from './format'

const plain = (s: string) => s.replace(/[\u00a0\u202f]/g, ' ')

describe('format', () => {
  const de = createFormat('de')
  const en = createFormat('en')
  it('formats amounts from decimal strings', () => {
    expect(plain(de.money('1234.50'))).toBe('1.234,50 €')
    expect(en.money('1234.50', 'GBP')).toBe('£1,234.50')
  })
  it('keeps a calendar day on its day', () => {
    expect(de.date('2026-01-01')).toMatch(/^1\. Jan\.? 2026$/)
    expect(localDay(1, new Date(2026, 11, 31, 23, 59))).toBe('2027-01-01')
    expect(localDay(0, new Date(2026, 11, 31, 0, 1))).toBe('2026-12-31')
  })
  it('counts days across the change to summer time', () => {
    expect(daysUntil('2026-04-01', '2026-03-25')).toBe(7)
    expect(daysUntil('2026-10-20', '2026-10-28')).toBe(-8)
  })
  it('says how long ago and how far away', () => {
    const now = Date.parse('2026-12-26T12:00:00Z')
    expect(de.ago('2026-12-26T09:00:00Z', now)).toBe('vor 3 Stunden')
    expect(de.inDays(localDay(1))).toBe('morgen')
    expect(en.inDays(localDay(-3))).toBe('3 days ago')
  })
  it('formats sizes and account numbers', () => {
    expect(plain(de.bytes(1_250_000))).toBe('1,3 MB')
    expect(plain(de.bytes(0))).toMatch(/^0/)
    expect(de.iban('DE02120300000000202051')).toBe('DE02 1203 0000 0000 2020 51')
  })
})
