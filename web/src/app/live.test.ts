import { QueryClient } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError, keys, type Document, type DocumentDetail, type Me } from '@/api'
import type { DocumentLists } from './documents'
import { connectEvents } from './live'

class FakeSource extends EventTarget {
  static CLOSED = 2
  static all: FakeSource[] = []
  readyState = 1
  onopen?: () => void
  onerror?: () => void
  close = vi.fn()
  constructor() {
    super()
    FakeSource.all.push(this)
  }
  emit = (type: string, data: unknown) => this.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data) }))
}

beforeEach(() => {
  vi.useFakeTimers()
  FakeSource.all = []
  vi.stubGlobal('EventSource', FakeSource)
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

const flushed = async () => {
  await vi.advanceTimersByTimeAsync(300)
}

it('takes the steps of a document from the events and asks once when it is done', async () => {
  const client = new QueryClient()
  const get = vi.spyOn(api.documents, 'get')
  const spy = vi.spyOn(client, 'invalidateQueries')
  client.setQueryData(keys.document('d1'), { id: 'd1', status: 'processing', processing: { step: 'ocr' } })
  const stop = connectEvents(client)
  const source = FakeSource.all[0]
  for (const step of ['ocr', 'classify', 'embed']) source.emit('document', { id: 'd1', status: 'processing', step })
  expect(client.getQueryData<Document>(keys.document('d1'))?.processing?.step).toBe('embed')
  await flushed()
  expect(spy.mock.calls.filter(([f]) => f?.queryKey?.[0] === 'documents')).toHaveLength(1)
  expect(get).not.toHaveBeenCalled()
  // A failure comes with the same status and step.
  source.emit('document', { id: 'd1', status: 'processing', step: 'embed' })
  await vi.advanceTimersByTimeAsync(2000)
  expect(spy.mock.calls.filter(([f]) => f?.queryKey?.[0] === 'documents')).toHaveLength(2)
  stop()
  expect(source.close).toHaveBeenCalled()
})

it('fetches only the changed documents of a long list', async () => {
  const client = new QueryClient()
  const doc = (id: string, title = id) => ({ id, title, status: 'filed' }) as DocumentDetail
  const page = (...ids: string[]) => ({ items: ids.map((id) => doc(id)), nextCursor: 'x', total: 9 })
  const key = keys.documentList({ status: 'filed' })
  client.setQueryData(key, { pages: [page('a', 'b'), page('c', 'd'), page('e', 'f'), page('g', 'h')], pageParams: [] })
  const server: Record<string, DocumentDetail> = { b: doc('b', 'neu'), d: { ...doc('d'), status: 'trashed' }, n: doc('n') }
  vi.spyOn(api.documents, 'get').mockImplementation((id) => (server[id] ? Promise.resolve(server[id]) : Promise.reject(new ApiError(404, 'not_found', ''))))
  const list = vi.spyOn(api.documents, 'list').mockResolvedValue({ items: [doc('n'), doc('a')], nextCursor: 'y', total: 8 })
  const stop = connectEvents(client)
  for (const id of ['b', 'd', 'f', 'n']) FakeSource.all[0].emit('document', { id, status: 'filed' })
  await flushed()
  await vi.waitFor(() => {
    const data = client.getQueryData<DocumentLists>(key)
    expect(data?.pages.map((p) => p.items.map((d) => d.title).join(''))).toEqual(['naneu', 'c', 'e', 'gh'])
    expect(data?.pages[0]?.total).toBe(8)
  })
  expect(list).toHaveBeenCalledTimes(1)
  stop()
})

it('refreshes the channels after a change of status', async () => {
  const client = new QueryClient()
  const spy = vi.spyOn(client, 'invalidateQueries')
  const stop = connectEvents(client)
  FakeSource.all[0].emit('channel', { id: 'c1' })
  await flushed()
  expect(spy).toHaveBeenCalledWith({ queryKey: keys.channels() })
  stop()
})

it('updates the counter without a request', () => {
  const client = new QueryClient()
  client.setQueryData(keys.me(), { inboxCount: 1 })
  const stop = connectEvents(client)
  FakeSource.all[0].emit('inbox', { count: 7 })
  expect(client.getQueryData<Me>(keys.me())?.inboxCount).toBe(7)
  stop()
})

it('connects again after the server closed the stream and refreshes everything', () => {
  const client = new QueryClient()
  const spy = vi.spyOn(client, 'invalidateQueries')
  const stop = connectEvents(client)
  const source = FakeSource.all[0]
  source.readyState = 2
  source.onerror?.()
  vi.advanceTimersByTime(1000)
  expect(FakeSource.all).toHaveLength(2)
  FakeSource.all[1].onopen?.()
  expect(spy).toHaveBeenCalledWith()
  stop()
})

it('loads everything once after several changes of rights', async () => {
  const client = new QueryClient()
  const spy = vi.spyOn(client, 'invalidateQueries')
  const stop = connectEvents(client)
  FakeSource.all[0].emit('document', { id: 'd1', status: 'filed' })
  for (let i = 0; i < 5; i++) FakeSource.all[0].emit('membership', {})
  await flushed()
  expect(spy.mock.calls).toEqual([[]])
  stop()
})
