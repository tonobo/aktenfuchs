import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError } from '@/api'
import { useMockServer } from '@/test/mock-server'
import { dropForeignPush, signOutPush } from './push'

const sub = { endpoint: 'https://push.example.org/1', toJSON: () => ({ endpoint: 'https://push.example.org/1' }), unsubscribe: vi.fn(() => Promise.resolve(true)) }

beforeEach(() => {
  useMockServer()
  sub.unsubscribe.mockClear()
  vi.stubGlobal('PushManager', class {})
  Object.defineProperty(navigator, 'serviceWorker', { configurable: true, value: { getRegistration: () => Promise.resolve({ pushManager: { getSubscription: () => Promise.resolve(sub) } }) } })
})
afterEach(() => {
  vi.restoreAllMocks()
  Reflect.deleteProperty(navigator, 'serviceWorker')
})

it('ends a subscription that somebody else left, and keeps the own one', async () => {
  await api.push.subscribe(sub.toJSON())
  await dropForeignPush()
  expect(sub.unsubscribe).not.toHaveBeenCalled()
  await api.push.unsubscribe(sub.toJSON())
  await dropForeignPush()
  expect(sub.unsubscribe).toHaveBeenCalledOnce()
})

it('ends messages in server and browser when signing out', async () => {
  await api.push.subscribe(sub.toJSON())
  const left = vi.fn(async () => expect((await api.push.list()).items).toEqual([]))
  await signOutPush(left)
  expect(left).toHaveBeenCalledOnce()
  expect(sub.unsubscribe).toHaveBeenCalledOnce()
})

it('keeps messages when signing out did not work', async () => {
  await api.push.subscribe(sub.toJSON())
  await expect(signOutPush(() => Promise.reject(new ApiError(500, 'internal', '')))).rejects.toThrow()
  expect(sub.unsubscribe).not.toHaveBeenCalled()
  await vi.waitFor(async () => expect((await api.push.list()).items).toHaveLength(1))
})
