/**
 * A small Markdown reader for answers: paragraphs, headings, lists, tables, quotes,
 * code, emphasis, links and citations such as [1]. It returns data, never HTML, so
 * whatever a document or model writes can only become text. Images are left out:
 * loading one would tell a foreign server about the chat.
 */
export type Inline =
  | { type: 'text' | 'code'; text: string }
  | { type: 'strong' | 'em' | 'del'; children: Inline[] }
  | { type: 'cite'; n: number }
  | { type: 'break' }
export type Align = 'left' | 'center' | 'right'
export type Block =
  | { type: 'paragraph'; children: Inline[] }
  | { type: 'heading'; level: number; children: Inline[] }
  | { type: 'list'; ordered: boolean; start: number; items: Block[][] }
  | { type: 'table'; align: (Align | undefined)[]; head: Inline[][]; rows: Inline[][][] }
  | { type: 'quote'; children: Block[] }
  | { type: 'code'; text: string }
  | { type: 'rule' }

const FENCE = /^ {0,3}(`{3,}|~{3,})/
const HEADING = /^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$/
const RULE = /^ {0,3}([-*_])(?:\s*\1){2,}\s*$/
const ITEM = /^(\s*)([-*+•]|\d{1,9}[.)])\s+(.*)$/
const QUOTE = /^ {0,3}>\s?(.*)$/
const SEPARATOR = /^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/
const MAX_DEPTH = 8

const indent = (line: string) => /^\s*/.exec(line.replace(/\t/g, '    '))?.[0].length ?? 0
const isTable = (lines: string[], i: number) => (lines[i] ?? '').includes('|') && (lines[i + 1] ?? '').includes('-') && SEPARATOR.test(lines[i + 1] ?? '') && cells(lines[i] ?? '').length === cells(lines[i + 1] ?? '').length
const startsBlock = (lines: string[], i: number) => {
  const line = lines[i] ?? ''
  return FENCE.test(line) || HEADING.test(line) || RULE.test(line) || ITEM.test(line) || QUOTE.test(line) || isTable(lines, i)
}

/** Cells of a table row; `\|` and pipes in code do not split. */
function cells(row: string): string[] {
  const out = ['']
  let code = false
  const s = row.trim().replace(/^\|/, '').replace(/(?<!\\)\|$/, '')
  for (let i = 0; i < s.length; i++) {
    const c = s.charAt(i)
    if (c === '\\' && s[i + 1] === '|') {
      out[out.length - 1] += '|'
      i++
    } else if (c === '|' && !code) out.push('')
    else {
      if (c === '`') code = !code
      out[out.length - 1] += c
    }
  }
  return out.map((x) => x.trim())
}

/** `streaming` holds back a table whose second line has not arrived, so it never flashes up as raw text. */
export function parseMarkdown(source: string, streaming = false): Block[] {
  const lines = source.replace(/\r\n?/g, '\n').split('\n')
  if (streaming) {
    const last = lines.at(-1) ?? ''
    const before = lines.at(-2)
    if (/^\s*\|/.test(last) && !before?.includes('|')) lines.pop()
    else if (/^\s*\|/.test(before ?? '') && !lines.at(-3)?.includes('|') && /^[\s|:-]*$/.test(last)) lines.splice(-2)
  }
  return blocks(lines, 0)
}

function blocks(lines: string[], depth: number): Block[] {
  const out: Block[] = []
  let i = 0
  while (i < lines.length) {
    const line = lines[i] ?? ''
    if (!line.trim()) {
      i++
      continue
    }
    const fence = FENCE.exec(line)?.[1]
    if (fence) {
      const body: string[] = []
      for (i++; i < lines.length && !(lines[i] ?? '').trim().startsWith(fence); i++) body.push(lines[i] ?? '')
      i++
      out.push({ type: 'code', text: body.join('\n') })
      continue
    }
    const heading = HEADING.exec(line)
    if (heading) {
      out.push({ type: 'heading', level: heading[1]?.length ?? 1, children: parseInline(heading[2] ?? '') })
      i++
      continue
    }
    if (RULE.test(line)) {
      out.push({ type: 'rule' })
      i++
      continue
    }
    if (isTable(lines, i)) {
      const head = cells(line)
      const align = cells(lines[i + 1] ?? '').map((c): Align | undefined => (c.endsWith(':') ? (c.startsWith(':') ? 'center' : 'right') : c.startsWith(':') ? 'left' : undefined))
      const rows: Inline[][][] = []
      for (i += 2; i < lines.length && (lines[i] ?? '').includes('|') && (lines[i] ?? '').trim(); i++) {
        const row = cells(lines[i] ?? '')
        rows.push(head.map((_, c) => parseInline(row[c] ?? '')))
      }
      out.push({ type: 'table', align, head: head.map((c) => parseInline(c)), rows })
      continue
    }
    if (QUOTE.test(line)) {
      const body: string[] = []
      for (; i < lines.length; i++) {
        const m = QUOTE.exec(lines[i] ?? '')
        if (!m) break
        body.push(m[1] ?? '')
      }
      out.push(depth < MAX_DEPTH ? { type: 'quote', children: blocks(body, depth + 1) } : { type: 'paragraph', children: parseInline(body.join('\n')) })
      continue
    }
    const item = ITEM.exec(line)
    if (item && depth < MAX_DEPTH) {
      const [list, next] = readList(lines, i, depth)
      out.push(list)
      i = next
      continue
    }
    const text = [line]
    for (i++; i < lines.length && (lines[i] ?? '').trim() && !startsBlock(lines, i); i++) text.push(lines[i] ?? '')
    out.push({ type: 'paragraph', children: parseInline(text.map((l) => l.trimStart()).join('\n')) })
  }
  return out
}

function readList(lines: string[], from: number, depth: number): [Block, number] {
  const first = ITEM.exec(lines[from] ?? '')
  const base = indent(lines[from] ?? '')
  const ordered = /\d/.test(first?.[2] ?? '')
  const items: string[][] = []
  let content = 0
  let i = from
  for (; i < lines.length; i++) {
    const line = lines[i] ?? ''
    if (!line.trim()) {
      // A blank line ends the list unless the next line still belongs to it.
      const next = lines[i + 1] ?? ''
      const more = ITEM.exec(next)
      if (next.trim() && (indent(next) >= content || (more && indent(next) >= base && /\d/.test(more[2] ?? '') === ordered))) {
        items.at(-1)?.push('')
        continue
      }
      break
    }
    const m = ITEM.exec(line)
    const at = indent(line)
    if (m && at < base + 2 && !RULE.test(line)) {
      if (at < base || /\d/.test(m[2] ?? '') !== ordered) break
      items.push([m[3] ?? ''])
      content = at + (m[2]?.length ?? 1) + 1
    } else if (at > base) items.at(-1)?.push(line.replace(/\t/g, '    ').slice(Math.min(at, content)))
    else if (!startsBlock(lines, i) && (lines[i - 1] ?? '').trim()) items.at(-1)?.push(line)
    else break
  }
  return [{ type: 'list', ordered, start: ordered ? Number.parseInt(first?.[2] ?? '1', 10) : 1, items: items.map((x) => blocks(x, depth + 1)) }, i]
}

const ESCAPED = /^\\([\\`*_{}[\]()#+\-.!|~<>$])/
const CODE = /^(`+)(?!`)([\s\S]*?[^`])\1(?!`)/
const CITES = /^\[(\d{1,3}(?:\s*,\s*\d{1,3})*)\](?!\()/
const IMAGE = /^!\[([^\]]*)\]\([^)]*\)/
const LINK = /^\[((?:[^[\]\\]|\\.|\[[^\]]*\])+)\]\(\s*<?([^\s)>]+)>?(?:\s+"[^"]*")?\s*\)/
const MARKS: [RegExp, 'strong' | 'em' | 'del'][] = [
  [/^\*\*(?=\S)([\s\S]*?\S)\*\*(?!\*)/, 'strong'],
  [/^__(?=\S)([\s\S]*?\S)__(?![\p{L}\p{N}_])/u, 'strong'],
  [/^~~(?=\S)([\s\S]*?\S)~~/, 'del'],
  [/^\*(?=[^\s*])([\s\S]*?[^\s*])\*(?!\*)/, 'em'],
  [/^_(?=[^\s_])([\s\S]*?[^\s_])_(?![\p{L}\p{N}_])/u, 'em'],
]

export function parseInline(s: string, depth = 0): Inline[] {
  const out: Inline[] = []
  let text = ''
  const push = (node: Inline) => {
    if (text) out.push({ type: 'text', text })
    text = ''
    out.push(node)
  }
  let i = 0
  scan: while (i < s.length) {
    const c = s.charAt(i)
    // Most characters start nothing.
    if (!/[\\`*_~[!<\nhm]/i.test(c)) {
      text += c
      i++
      continue
    }
    const rest = s.slice(i)
    const wordBefore = /[\p{L}\p{N}]/u.test(s.charAt(i - 1))
    let m: RegExpExecArray | null
    if (c === '\n') {
      if (/ {2}$/.test(text)) {
        text = text.trimEnd()
        push({ type: 'break' })
      } else text += ' '
      i++
    } else if ((m = ESCAPED.exec(rest))) {
      text += m[1]
      i += m[0].length
    } else if ((m = CODE.exec(rest))) {
      push({ type: 'code', text: (m[2] ?? '').replace(/^ (.+) $/s, '$1') })
      i += m[0].length
    } else if ((m = IMAGE.exec(rest))) {
      text += m[1]
      i += m[0].length
    } else if ((m = CITES.exec(rest))) {
      for (const n of (m[1] ?? '').split(',')) push({ type: 'cite', n: Number(n) })
      i += m[0].length
    } else if ((m = LINK.exec(rest)) && depth < MAX_DEPTH) {
      // No links: strangers write the documents, and an address can carry data away. The server removes them as well.
      parseInline(m[1] ?? '', depth + 1).forEach(push)
      i += m[0].length
    } else if (/^<br\s*\/?>/i.test(rest)) {
      push({ type: 'break' })
      i += rest.indexOf('>') + 1
    } else {
      if (depth < MAX_DEPTH)
        for (const [pattern, type] of MARKS) {
          if (c === '_' && wordBefore) break
          const hit = pattern.exec(rest)
          if (!hit) continue
          push({ type, children: parseInline(hit[1] ?? '', depth + 1) })
          i += hit[0].length
          continue scan
        }
      text += c
      i++
    }
  }
  if (text) out.push({ type: 'text', text })
  return out
}

/** The answer without marks, for the clipboard of people who paste it into a mail. */
export const plainText = (source: string) => source.replace(/\s?\[\d{1,3}(?:\s*,\s*\d{1,3})*\](?!\()/g, '').replace(/\*\*|__|^#{1,6}\s+/gm, '').trim()
