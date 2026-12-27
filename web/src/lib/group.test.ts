import { expect, it, vi } from 'vitest'
import { groupBy } from './group'
import { randomId } from './id'

it('groups in the order of appearance', () => {
  expect([...groupBy([3, 1, 4, 5], (n) => n % 2)]).toEqual([[1, [3, 1, 5]], [0, [4]]])
})

it('makes ids without https', () => {
  vi.stubGlobal('crypto', { getRandomValues: (b: Uint8Array) => b.fill(255) })
  expect(randomId()).toBe('ffffffff-ffff-4fff-bfff-ffffffffffff')
  vi.unstubAllGlobals()
})
