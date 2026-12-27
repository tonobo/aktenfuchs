import { expect, test } from 'vitest'
import type { DocumentDetail } from '@/api'
import de from '@/pages/document/locales/de.json'
import { downloadsOf } from './downloads'

const file = (role: 'original' | 'archive', more = {}) => ({ role, mime: 'application/pdf', size: 1, filename: 'a.pdf', version: 1, ...more })
const text = (key: string) => key.split('.').reduce<unknown>((o, k) => (o as Record<string, unknown>)[k], de)
const names = (...files: DocumentDetail['files']) => downloadsOf({ id: 'x', files }).map((d) => `${d.kind}: ${String(text(d.label))}`)

test('the file without a password comes first, and both have plain names', () => {
  expect(names(file('original', { protection: 'password' }), file('archive', { own: true }))).toEqual(['archive: Version von aktenfuchs (ohne Passwort)', 'original: Original (mit Passwort)'])
  expect(names(file('original', { protection: 'restricted' }), file('archive', { own: true }))).toEqual(['archive: Version von aktenfuchs (ohne Einschränkungen)', 'original: Original (mit Einschränkungen)'])
})

test('a version of our own is offered, a copy of the original is not', () => {
  expect(names(file('original'), file('archive', { own: true }))).toEqual(['original: Original', 'archive: Version von aktenfuchs (PDF)'])
  expect(names(file('original'), file('archive'))).toEqual(['original: Original laden'])
  expect(names(file('original', { protection: 'password' }))).toEqual(['original: Original laden'])
  expect(names(file('archive', { own: true }))).toEqual(['archive: Datei laden'])
})
