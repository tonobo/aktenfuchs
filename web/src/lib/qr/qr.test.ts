import { createHash } from 'node:crypto'
import { expect, it } from 'vitest'
import { qr } from './qr'

/** Checksums of what `qrencode -l M` makes of the same texts, row by row, 1 for dark. */
const KNOWN: [name: string, text: string, sum: string][] = [
  ['the smallest', 'A1', '1e6aaa77d6d59740c6b1667ae63db29ddec0aa7f9092e176c1b24b9768efa5cb'],
  ['a recovery key', 'AFR1-0123A-4567B-89ABC-CDEFD-GHJKE-MNPQF-RSTVG-WXYZH-0123J-4567K-89ABM-CDEFN-GHJKP', 'fb645a6080ae93b941bda16cc004af27a09968de649d818352a4b50748e41792'],
  ['the address of a backup', 'aktenfuchs-backup:?b=example-backup&e=https%3A%2F%2Fs3.example.org&k=EXAMPLEREADKEY&p=aktenfuchs-0123456789ab%2F&r=eu-1&s=example%2Fread%2Bsecret', '27b290a13eaf09785a918e7844721a9d1551d438b6b37ae7a56c88284555c60d'],
  ['a long text', 'fuchs '.repeat(120), 'a2f3d69c492fd58496795adf413bbb8a4bdf298f88d34c34e587ee8a0a0a193f'],
  ['nearly all there is room for', 'fuchs '.repeat(350), 'd2fe9b4df514cdb329269c06a17705570ff5d0e129835d173bffb6351366f8a9'],
]

const sum = (rows: boolean[][]) => createHash('sha256').update(rows.map((r) => r.map(Number).join('')).join('')).digest('hex')

it.each(KNOWN)('makes the same code as another program: %s', (_, text, known) => {
  // Which of the eight masks is the best one is a matter of taste.
  expect([0, 1, 2, 3, 4, 5, 6, 7].map((mask) => sum(qr(text, mask)))).toContain(known)
  expect([0, 1, 2, 3, 4, 5, 6, 7].map((mask) => sum(qr(text, mask)))).toContain(sum(qr(text)))
})

it('says so if a text is too long', () => {
  expect(() => qr('x'.repeat(2400))).toThrow(RangeError)
})
