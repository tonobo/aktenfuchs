import { describe, expect, it } from 'vitest'
import { parseInline, parseMarkdown, type Block } from './markdown'

const text = (s: string) => ({ type: 'text', text: s })
const only = (s: string, streaming = false): Block | undefined => parseMarkdown(s, streaming)[0]

describe('inline', () => {
  it('reads emphasis, code and nested marks', () => {
    expect(parseInline('**1.012,46 €** und *kursiv* `x*y*`')).toEqual([{ type: 'strong', children: [text('1.012,46 €')] }, text(' und '), { type: 'em', children: [text('kursiv')] }, text(' '), { type: 'code', text: 'x*y*' }])
    expect(parseInline('**a *b* c**')).toEqual([{ type: 'strong', children: [text('a '), { type: 'em', children: [text('b')] }, text(' c')] }])
  })
  it('leaves arithmetic, file names and unfinished marks alone', () => {
    for (const s of ['3 * 4 * 5', 'scan_0042_final.pdf', '**noch nicht', '[1', 'a_b_c']) expect(parseInline(s)).toEqual([text(s)])
  })
  it('finds citations, also in lists of numbers', () => {
    expect(parseInline('so [1], [2, 3]')).toEqual([text('so '), { type: 'cite', n: 1 }, text(', '), { type: 'cite', n: 2 }, { type: 'cite', n: 3 }])
  })
  it('never turns HTML, scripts or images into anything but text', () => {
    expect(parseInline('<img src=x onerror=alert(1)>')).toEqual([text('<img src=x onerror=alert(1)>')])
    expect(parseInline('![Logo](https://tracker.example.org/x.png)')).toEqual([text('Logo')])
  })
  it('makes no links, because an address can carry data away', () => {
    const plain = (x: string) => parseInline(x).map((n) => ('text' in n ? n.text : n.type)).join('')
    expect(plain('Siehe [hier](https://example.org/?q=geheim) und **x**')).toBe('Siehe hier und strong')
    expect(plain('Siehe https://example.org/a_b_c.')).toBe('Siehe https://example.org/a_b_c.')
    expect(plain('[klick](javascript:alert(1))')).toContain('klick')
  })
})

describe('blocks', () => {
  it('reads tables with alignment, escaped pipes and missing cells', () => {
    expect(only('| Monat | Betrag |\n|---|--:|\n| Jan \\| Feb | **99,90 €** |\n| Mär |')).toEqual({
      type: 'table', align: [undefined, 'right'], head: [[text('Monat')], [text('Betrag')]],
      rows: [[[text('Jan | Feb')], [{ type: 'strong', children: [text('99,90 €')] }]], [[text('Mär')], []]],
    })
  })
  it('holds back a table until it is one', () => {
    expect(parseMarkdown('Hier:\n\n| Monat | Bet', true)).toHaveLength(1)
    expect(parseMarkdown('Hier:\n\n| Monat | Betrag |\n|--', true)).toHaveLength(1)
    expect(parseMarkdown('Hier:\n\n| Monat | Betrag |\n|---|---|\n', true)[1]?.type).toBe('table')
  })
  it('reads nested and ordered lists', () => {
    const list = only('3. eins\n   - a\n   - b\n4. zwei\n\n5. drei')
    expect(list).toMatchObject({ type: 'list', ordered: true, start: 3 })
    expect(list?.type === 'list' && list.items).toHaveLength(3)
    expect(list?.type === 'list' && list.items[0]?.[1]).toMatchObject({ type: 'list', ordered: false, items: [[{ type: 'paragraph' }], [{ type: 'paragraph' }]] })
  })
  it('separates paragraphs, headings, quotes, code and rules', () => {
    expect(parseMarkdown('# T\nText\nweiter\n\n> Zitat\n\n```js\n<b>\n```\n---').map((b) => b.type)).toEqual(['heading', 'paragraph', 'quote', 'code', 'rule'])
    expect(only('```\noffen')).toEqual({ type: 'code', text: 'offen' })
  })
  it('stays quick with hostile input', () => {
    const start = performance.now()
    for (const s of ['*'.repeat(5000), '['.repeat(5000), '> '.repeat(3000), '`'.repeat(5001), '- '.repeat(3000), '_a'.repeat(4000)]) parseMarkdown(s)
    expect(performance.now() - start).toBeLessThan(1500)
  })
})
