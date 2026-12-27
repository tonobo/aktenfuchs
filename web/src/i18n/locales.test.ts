import { describe, expect, it } from 'vitest'
import de from './de'
import en from './en'

function flatten(o: object, prefix = ''): Record<string, string> {
  return Object.assign({}, ...Object.entries(o).map(([k, v]) => (typeof v === 'object' && v !== null ? flatten(v, `${prefix}${k}.`) : { [prefix + k]: String(v) }))) as Record<string, string>
}
const variables = (s: string) => [...s.matchAll(/\{\{\s*(\w+)/g)].map((m) => m[1]).sort()

describe('locales', () => {
  it('has the same namespaces in both languages', () => {
    expect(Object.keys(en).sort()).toEqual(Object.keys(de).sort())
    expect(Object.keys(de)).toEqual(expect.arrayContaining(['common', 'errors', 'inbox', 'archive', 'settings', 'palette']))
  })

  it.each(Object.keys(de))('%s: same keys and variables, no empty texts', (ns) => {
    const a = flatten(de[ns] ?? {})
    const b = flatten(en[ns] ?? {})
    expect(Object.keys(b).sort()).toEqual(Object.keys(a).sort())
    for (const key of Object.keys(a)) {
      expect(a[key]?.trim(), `de ${key}`).toBeTruthy()
      expect(b[key]?.trim(), `en ${key}`).toBeTruthy()
      expect(variables(b[key] ?? ''), key).toEqual(variables(a[key] ?? ''))
    }
  })
})
