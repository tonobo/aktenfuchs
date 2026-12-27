const fold = (s: string) => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase()

/** Every typed word begins a word of the name, in any order: "ein mo" finds "Einstellungen, Dunkelmodus". */
export function matches(name: string, q: string): boolean {
  const words = fold(name).split(/[^\p{L}\p{N}]+/u)
  return fold(q).split(/\s+/).filter(Boolean).every((part) => words.some((w) => w.startsWith(part)))
}

const ASKING = /^(wer|wie|was|wo|wann|warum|wieso|welche[rsnm]?|wieviel|wessen|habe?n?|hat|gibt|ist|sind|kann|muss|soll|zeig|erklär|fass|who|how|what|where|when|why|which|whose|do|does|did|have|has|is|are|can|should|show|explain|summari[sz]e)\s+\S+/i

/** Reads like a question for the chat rather than words to look up. */
export const looksLikeQuestion = (q: string) => /\S\?\s*$/.test(q) || (ASKING.test(q.trim()) && q.trim().split(/\s+/).length > 2)
