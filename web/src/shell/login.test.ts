import { expect, it } from 'vitest'
import { safeNext } from './login'

it('only follows paths of this app', () => {
  expect(safeNext('/documents/1?page=2')).toBe('/documents/1?page=2')
  for (const bad of [undefined, '', 'https://example.org', '//example.org', '/\\example.org', '/\t/example.org', '/\n/example.org', '/\r\\example.org', 'javascript:alert(1)']) expect(safeNext(bad)).toBe('/')
})
