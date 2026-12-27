const QUOTED = /"[^"]*"|„[^“”"]*[“”"]|“[^”]*”/g
const tidy = (s: string) => s.replace(/\s+/g, ' ').trim()

/** The search text with one phrase as plain words. */
export function withoutPhrase(q: string, phrase: string): string {
  return tidy(q.replace(QUOTED, (m) => (m.slice(1, -1).trim().toLowerCase() === phrase.trim().toLowerCase() ? phrase : m)))
}

const ENTITIES: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', '#39': "'", '#34': '"', '#x27': "'", apos: "'", nbsp: ' ' }
const decode = (s: string) => s.replace(/&(#?\w+);/g, (m, name: string) => ENTITIES[name] ?? m)

/** A snippet as text parts, so that nothing from a document is ever used as HTML. */
export function snippetParts(html: string): { text: string; hit: boolean }[] {
  return html.split(/(<mark>.*?<\/mark>)/s).flatMap((part) => {
    const hit = part.startsWith('<mark>') && part.endsWith('</mark>')
    const text = decode(hit ? part.slice(6, -7) : part)
    return text ? [{ text, hit }] : []
  })
}

/** What the viewer looks for on the page: the words that were really found there, else the search text. */
export function hitText(html: string, q: string): string {
  const words = new Map(snippetParts(html).filter((p) => p.hit).map((p) => [p.text.toLowerCase(), p.text]))
  return words.size ? [...words.values()].join(' ') : q
}
