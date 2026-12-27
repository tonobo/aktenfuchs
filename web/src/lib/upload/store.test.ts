import { beforeEach, expect, it, vi } from 'vitest'
import { flush, isFor, sendUpload, uploads, type QueueChange, type QueuedUpload, type Send } from './store'

let stored: Map<string, QueuedUpload>
const entry = (id: string, more: Partial<QueuedUpload> = {}): QueuedUpload => ({ id, userId: 'mara', tenantId: 't', source: 'upload', file: new Blob(['x']), filename: `${id}.pdf`, createdAt: Number(id), ...more })

beforeEach(() => {
  stored = new Map()
  vi.spyOn(uploads, 'list').mockImplementation((user) => Promise.resolve([...stored.values()].filter((u) => u.userId === user)))
  vi.spyOn(uploads, 'get').mockImplementation((id) => Promise.resolve(stored.get(id)))
  vi.spyOn(uploads, 'put').mockImplementation((u) => Promise.resolve(stored.set(u.id, u).size))
  vi.spyOn(uploads, 'remove').mockImplementation((id) => Promise.resolve(void stored.delete(id)))
})

async function run(send: Send, user = 'mara', works = true) {
  const changes: QueueChange[] = []
  const done = await flush(user, (c) => changes.push(c), send, () => Promise.resolve(works))
  return { done, changes }
}

it('sends in order and forgets what arrived', async () => {
  for (const id of ['1', '2']) stored.set(id, entry(id))
  const { done, changes } = await run((u) => Promise.resolve({ documentId: `doc${u.id}` }))
  expect(done).toBe(true)
  expect(stored.size).toBe(0)
  expect(changes.map((c) => `${c.type} ${c.id}`)).toEqual(['sending 1', 'done 1', 'sending 2', 'done 2'])
})

it('keeps everything when the connection is gone', async () => {
  for (const id of ['1', '2']) stored.set(id, entry(id))
  const send = vi.fn<Send>(() => Promise.resolve('later' as const))
  const { done } = await run(send)
  expect(done).toBe(false)
  expect(stored.size).toBe(2)
  expect(send).toHaveBeenCalledOnce()
})

it('marks a refused file, goes on, and does not send it again by itself', async () => {
  for (const id of ['1', '2']) stored.set(id, entry(id))
  await run((u) => Promise.resolve(u.id === '1' ? { error: 'too_large' } : {}))
  expect([...stored.values()]).toMatchObject([{ id: '1', error: 'too_large' }])
  const again = vi.fn<Send>()
  await run(again)
  expect(again).not.toHaveBeenCalled()
})

it('goes on behind a file that the server fails at, and asks people to look at it after some tries', async () => {
  for (const id of ['1', '2', '3']) stored.set(id, entry(id))
  const send: Send = (u) => Promise.resolve(u.id === '1' ? 'broken' : {})
  expect((await run(send)).done).toBe(false)
  expect([...stored.keys()]).toEqual(['1'])
  for (let i = 0; i < 3; i++) await run(send)
  expect(stored.get('1')?.error).toBeUndefined()
  const { done, changes } = await run(send)
  expect(done).toBe(true)
  expect(changes.at(-1)).toEqual({ type: 'failed', id: '1', error: 'internal' })
  expect(stored.get('1')?.error).toBe('internal')
})

it('stops when the server fails at everything', async () => {
  for (let i = 1; i <= 9; i++) stored.set(`${i}`, entry(`${i}`))
  const send = vi.fn<Send>(() => Promise.resolve('broken' as const))
  await run(send)
  expect(send).toHaveBeenCalledTimes(3)
  // An outage of any length: afterwards everything goes on by itself.
  for (let i = 0; i < 9; i++) await run(send)
  expect(stored.size).toBe(9)
  expect([...stored.values()].filter((u) => u.error || u.tries)).toEqual([])
})

it('blames no file while the server fails at everything else, too', async () => {
  stored.set('1', entry('1'))
  const send: Send = () => Promise.resolve('broken')
  for (let i = 0; i < 9; i++) expect((await run(send, 'mara', false)).done).toBe(false)
  expect(stored.get('1')).toEqual(entry('1'))
  // The server is back, and it is this file after all.
  for (let i = 0; i < 5; i++) await run(send)
  expect(stored.get('1')?.error).toBe('internal')
})

it('asks the server for something else before it blames a file', async () => {
  for (const [status, tries] of [[503, undefined], [500, undefined], [401, undefined], [200, 1]] as const) {
    stored.set('1', entry('1'))
    vi.stubGlobal('fetch', (url: string) => Promise.resolve(new Response('{"error":{"code":"internal","message":""}}', { status: url === '/api/v1/me' ? status : 500 })))
    await flush('mara', () => undefined)
    expect(stored.get('1')?.tries, `${status}`).toBe(tries)
  }
  vi.unstubAllGlobals()
})

it('tells a server that fails at a file from one that is not there', async () => {
  const answers: [number, string, unknown][] = [
    [500, '{"error":{"code":"internal","message":""}}', 'broken'], [500, '<html>', 'later'], [502, '<html>', 'later'], [503, '{"error":{"code":"unavailable","message":""}}', 'later'],
    [401, '{}', 'later'], [429, '{}', 'later'], [413, '<html>', { error: 'too_large' }], [200, '{"items":[{"documentId":"d"}]}', { documentId: 'd' }],
  ]
  for (const [status, body, want] of answers) {
    vi.stubGlobal('fetch', () => Promise.resolve(new Response(body, { status })))
    expect(await sendUpload(entry('1')), `${status} ${body}`).toEqual(want)
  }
  vi.unstubAllGlobals()
})

it('never sends the files of another user', async () => {
  stored.set('1', entry('1', { userId: 'jannis' }))
  const send = vi.fn<Send>()
  await run(send)
  expect(send).not.toHaveBeenCalled()
  expect(stored.size).toBe(1)
})

it('skips a file that was removed in the meantime', async () => {
  for (const id of ['1', '2']) stored.set(id, entry(id))
  const { changes } = await run(() => {
    stored.delete('2')
    return Promise.resolve({})
  })
  expect(changes.some((c) => c.id === '2')).toBe(false)
})

it('gives handed over files only to the same person, and only for a day', () => {
  const at = (hoursAgo: number, userId?: string) => ({ id: '1', files: [], source: 'share_target' as const, createdAt: Date.now() - hoursAgo * 3_600_000, userId })
  expect(isFor(at(1), 'mara')).toBe(true)
  expect(isFor(at(1, 'mara'), 'mara')).toBe(true)
  expect(isFor(at(1, 'jannis'), 'mara')).toBe(false)
  expect(isFor(at(25), 'mara')).toBe(false)
})
