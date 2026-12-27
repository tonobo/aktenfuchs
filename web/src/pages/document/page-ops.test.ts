import { expect, it } from 'vitest'
import { safeUrl } from '@/components/document/values'
import { pageOps, rangesOf } from './page-ops'

it('sends only pages that change', () => {
  expect(pageOps({ 1: { rotate: 90 }, 2: { rotate: 0 }, 3: { rotate: 180, delete: true }, 4: { delete: false } })).toEqual([{ page: 1, rotate: 90 }, { page: 3, delete: true }])
})

it('covers every page exactly once', () => {
  expect(rangesOf(new Set([4, 2]), 5)).toEqual([[1, 2], [3, 4], [5, 5]])
  expect(rangesOf(new Set(), 3)).toEqual([[1, 3]])
  expect(rangesOf(new Set([3, 9]), 3)).toEqual([[1, 3]])
})

it('opens only web and mail addresses', () => {
  expect(safeUrl('https://portal.example.org/a')).toBe('https://portal.example.org/a')
  expect(safeUrl('javascript:alert(1)')).toBeNull()
  expect(safeUrl('data:text/html,x')).toBeNull()
  expect(safeUrl(undefined)).toBeNull()
})
