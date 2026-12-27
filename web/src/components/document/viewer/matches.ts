/** Finds the words of a search in the text of a page and maps them back to its pieces. */

export type TextItem = { str: string; hasEOL?: boolean }
export type Range = [start: number, end: number]

/** `"zwei Worte" strom 89,90` to `["zwei Worte", "strom", "89,90"]`. Tiny words would mark half the page. */
export function termsOf(query: string): string[] {
  const phrases = [...query.matchAll(/"([^"]+)"/g)].map((m) => (m[1] ?? '').trim())
  const words = query.replace(/"[^"]*"?/g, ' ').split(/\s+/).map((w) => w.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}€%]+$/gu, ''))
  return [...new Set([...phrases, ...words.filter((w) => w.length > 2 || /\d/.test(w))])].filter(Boolean)
}

/** Text of a page as one string, with the position of each piece. A line end counts as a space. */
export function joinItems(items: readonly TextItem[]): { text: string; starts: number[] } {
  let text = ''
  const starts = items.map((i) => {
    const at = text.length
    text += i.str + (i.hasEOL ? '\n' : '')
    return at
  })
  return { text, starts }
}

export function findRanges(text: string, terms: readonly string[]): Range[] {
  if (!terms.length) return []
  // Longest first, so that a phrase wins over a word in it. Any white space matches a line break.
  const pattern = [...terms].sort((a, b) => b.length - a.length).map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/\s+/g, '\\s+')).join('|')
  return [...text.matchAll(new RegExp(pattern, 'giu'))].filter((m) => m[0]).map((m) => [m.index, m.index + m[0].length])
}

export type Segment = { text: string; match?: number }

/** Cuts one piece (`start` is its position in the page) into marked and plain segments. */
export function segments(str: string, start: number, ranges: readonly Range[]): Segment[] {
  const out: Segment[] = []
  let at = 0
  for (const [i, [from, to]] of ranges.entries()) {
    const a = Math.max(from - start, 0)
    const b = Math.min(to - start, str.length)
    if (a >= b) continue
    if (a > at) out.push({ text: str.slice(at, a) })
    out.push({ text: str.slice(a, b), match: i })
    at = b
  }
  if (at < str.length) out.push({ text: str.slice(at) })
  return out
}
