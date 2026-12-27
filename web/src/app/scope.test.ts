import { beforeEach, expect, it, vi } from 'vitest'
import { handleScope, setScope, syncScope } from './scope'

beforeEach(() => {
  handleScope(() => {})
  setScope(null)
})

it('lets the address decide and writes the choice into addresses without an owner', () => {
  expect(syncScope('a', ['a', 'b'])).toBeUndefined()
  expect(syncScope(undefined, ['a', 'b'])).toEqual({ tenant: 'a' })
  expect(syncScope('b', ['a', 'b'])).toBeUndefined()
  expect(syncScope(undefined, ['a', 'b'])).toEqual({ tenant: 'b' })
})

it('drops an owner that the user cannot choose', () => {
  expect(syncScope('x', ['a'])).toEqual({ tenant: undefined })
  expect(syncScope(undefined, ['a'])).toBeUndefined()
})

it('tells the router about a choice', () => {
  const changed = vi.fn()
  handleScope(changed)
  setScope('a')
  expect(changed).toHaveBeenCalledWith('a')
  setScope(null)
  expect(syncScope(undefined, ['a'])).toBeUndefined()
})
