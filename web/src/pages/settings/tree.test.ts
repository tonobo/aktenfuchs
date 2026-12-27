import { expect, it } from 'vitest'
import type { Tag } from '@/api'
import { tagTree, withDescendants } from './tree'

const tag = (id: string, parentId: string | null = null): Tag => ({ id, tenantId: 't', name: id, color: '', parentId })

it('puts children below their parent and keeps orphans', () => {
  expect(tagTree([tag('b'), tag('b2', 'b'), tag('a'), tag('b1', 'b'), tag('x', 'gone')]).map((r) => [r.tag.id, r.depth])).toEqual([['a', 0], ['b', 0], ['b1', 1], ['b2', 1], ['x', 0]])
})

it('finds everything below a tag', () => {
  expect([...withDescendants([tag('c', 'b'), tag('b', 'a'), tag('a'), tag('z')], 'a')].sort()).toEqual(['a', 'b', 'c'])
})
