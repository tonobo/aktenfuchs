/**
 * The form of a recovery key: AFR1 and 13 groups of five characters, the last of which checks the
 * other four. The same as in internal/backup/keys/recovery.go. The server decides; this only says
 * at once, and in the language of the reader, where a typing error is.
 */
export const GROUPS = 13
const PREFIX = 'AFR1'
const ALPHABET = '0123456789ABCDEFGHJKMNPQRSTVWXYZ'

function times(a: number, b: number): number {
  let p = 0
  for (; b > 0; b >>= 1) {
    if (b & 1) p ^= a
    a <<= 1
    if (a & 32) a ^= 0b100101
  }
  return p
}
const power = (n: number) => Array.from({ length: n }).reduce<number>((v) => times(v, 2), 1)

/** The check character of a group that is counted from 0. */
export const checkCharacter = (group: number, four: string) =>
  ALPHABET.charAt([...four].reduce((sum, c, i) => sum ^ times(ALPHABET.indexOf(c), power(i + 1)), power(group + 5)))

export type KeyMistake = { what: 'empty' | 'length' } | { what: 'group'; group: number }

/** What is wrong with a key that somebody has typed in, if anything. */
export function keyMistake(typed: string): KeyMistake | null {
  const text = typed.replace(/[\s\u2010\u2011\u2013-]/g, '').toUpperCase()
  if (!text) return { what: 'empty' }
  if (!text.startsWith(PREFIX) || text.length !== PREFIX.length + GROUPS * 5) return { what: 'length' }
  const rest = text.slice(PREFIX.length).replace(/O/g, '0').replace(/[IL]/g, '1')
  for (let g = 0; g < GROUPS; g++) {
    const part = rest.slice(g * 5, g * 5 + 5)
    if ([...part].some((c) => !ALPHABET.includes(c)) || checkCharacter(g, part.slice(0, 4)) !== part.charAt(4)) return { what: 'group', group: g + 1 }
  }
  return null
}
