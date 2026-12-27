import { expect, it } from 'vitest'
import { hitText, snippetParts, withoutPhrase } from './query'

it('turns a phrase into plain words', () => {
  expect(withoutPhrase('"grüner Strom" 2024', 'grüner Strom')).toBe('grüner Strom 2024')
  expect(withoutPhrase('„grüner Strom“ Tarif', 'grüner Strom')).toBe('grüner Strom Tarif')
})

it('reads snippets as text, never as HTML', () => {
  expect(snippetParts('Tarif <mark>Strom</mark> &amp; &lt;img onerror=x&gt;')).toEqual([{ text: 'Tarif ', hit: false }, { text: 'Strom', hit: true }, { text: ' & <img onerror=x>', hit: false }])
  expect(snippetParts('<b>x</b>')).toEqual([{ text: '<b>x</b>', hit: false }])
  expect(snippetParts('&amp;lt;')).toEqual([{ text: '&lt;', hit: false }])
})

it('hands the found words to the viewer', () => {
  expect(hitText('<mark>Strom</mark> und <mark>strom</mark> <mark>89,90</mark>', 'q')).toBe('strom 89,90')
  expect(hitText('nichts', 'Strom 2024')).toBe('Strom 2024')
})
