import { expect, it } from 'vitest'
import { findRanges, joinItems, segments, termsOf } from './matches'

it('keeps phrases together and drops tiny words', () => {
  expect(termsOf('was ist "Falkenstrom Natur" in 89,90 €?')).toEqual(['Falkenstrom Natur', 'was', 'ist', '89,90'])
  expect(termsOf('')).toEqual([])
})

it('finds a phrase that runs over several pieces and a line end', () => {
  const items = [{ str: 'im Tarif Falken' }, { str: 'strom', hasEOL: true }, { str: 'Natur, strom' }]
  const { text, starts } = joinItems(items)
  const ranges = findRanges(text, ['falkenstrom natur', 'strom'])
  expect(ranges.map(([a, b]) => text.slice(a, b))).toEqual(['Falkenstrom\nNatur', 'strom'])
  expect(items.map((x, i) => segments(x.str, starts[i], ranges))).toEqual([
    [{ text: 'im Tarif ' }, { text: 'Falken', match: 0 }],
    [{ text: 'strom', match: 0 }],
    [{ text: 'Natur', match: 0 }, { text: ', ' }, { text: 'strom', match: 1 }],
  ])
})

it('treats special characters as text', () => {
  expect(findRanges('Summe (netto) 1.234,50', ['(netto)', '1.234,50'])).toHaveLength(2)
  expect(findRanges('abc', ['.'])).toEqual([])
})
