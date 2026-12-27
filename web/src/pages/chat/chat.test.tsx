import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { api, ApiError, type ChatMessage, type ChatStreamHandlers } from '@/api'
import { queryClient } from '@/app/session'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import { stopAnswer, withBroken } from './answers'
import { ChatPage } from './index'

let server: ReturnType<typeof useMockServer>
beforeEach(() => {
  vi.restoreAllMocks()
  server = useMockServer()
  window.scrollTo = () => undefined
})
const open = (url: string) => renderPage(['/chat', '/chat/$chatId'], ChatPage, url)
const chatNamed = async (title: string) => (await api.chats.list()).items.find((c) => c.title.startsWith(title))?.id ?? ''
const sent = () => server.requests.filter((r) => r.startsWith('POST') && r.endsWith('/messages')).length

const m = (role: ChatMessage['role'], content: string, error?: string): ChatMessage => ({ id: `${role}-${content}-${error}`, role, content, error, citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: '' })
const contents = (list: ChatMessage[]) => list.map((x) => `${x.role[0]}:${x.content}${x.error ? `!${x.error}` : ''}`)

describe('answers that broke off', () => {
  const lost = { at: 2, question: 'B', message: m('assistant', 'halb', 'stopped') }
  it('stand behind their question, wherever the server is', () => {
    const base = [m('user', 'A'), m('assistant', 'a')]
    expect(contents(withBroken(base, [lost]))).toEqual(['u:A', 'a:a', 'u:B', 'a:halb!stopped'])
    expect(contents(withBroken([...base, m('user', 'B')], [lost]))).toEqual(['u:A', 'a:a', 'u:B', 'a:halb!stopped'])
    expect(contents(withBroken([...base, m('user', 'B'), m('user', 'C'), m('assistant', 'c')], [lost]))).toEqual(['u:A', 'a:a', 'u:B', 'a:halb!stopped', 'u:C', 'a:c'])
  })
  it('give way to what the server stored itself', () => {
    expect(contents(withBroken([m('user', 'A'), m('assistant', 'a'), m('user', 'B'), m('assistant', 'halb gespeichert')], [lost]))).toEqual(['u:A', 'a:a', 'u:B', 'a:halb gespeichert'])
  })
})

it('sends the question of the address once and shows the answer with its sources', async () => {
  const router = await open('/chat?q=Garantieschein')
  await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/chat\/.+/))
  expect(router.state.location.search).toEqual({})
  const sources = await screen.findByRole('list', { name: 'Quellen' }, { timeout: 4000 })
  expect(within(sources).getAllByRole('link')[0]?.getAttribute('href')).toMatch(/^\/documents\/.+\?page=1$/)
  expect(screen.getByRole('link', { name: 'In der Statistik zählen alle mit' }).getAttribute('href')).toBe('/stats')
  expect(sent()).toBe(1)
})

it('confirms an action only after a click', async () => {
  const user = userEvent.setup()
  const id = await chatNamed('Garantie')
  await open(`/chat/${id}`)
  await user.click(await screen.findByRole('button', { name: 'Ja, machen' }))
  expect(await screen.findByText('Erledigt')).toBeTruthy()
  expect(server.requests.filter((r) => r.includes('/actions/'))).toHaveLength(1)
})

it('shows a source that is gone without a link', async () => {
  await open(`/chat/${await chatNamed('Kündigungsfrist')}`)
  const sources = await screen.findByRole('list', { name: 'Quellen' })
  expect(within(sources).getAllByRole('listitem')).toHaveLength(2)
  expect(within(sources).getAllByRole('link')).toHaveLength(1)
})

it('keeps the text after stopping and asks again on demand', async () => {
  const user = userEvent.setup()
  const id = await chatNamed('Garantie')
  vi.spyOn(api.chats, 'send').mockImplementationOnce((_id, _q, on, signal) => {
    on.onDelta?.('Der Anfang')
    return new Promise((_, reject) => signal?.addEventListener('abort', () => reject(new DOMException('', 'AbortError'))))
  })
  await open(`/chat/${id}`)
  await user.type(await screen.findByRole('textbox', { name: 'Frag weiter' }), 'Und der Trockner?{Enter}')
  await screen.findByText('Der Anfang')
  await user.click(screen.getByRole('button', { name: 'Anhalten' }))
  expect(await screen.findByText('Angehalten.')).toBeTruthy()
  expect(screen.getByText('Der Anfang')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Noch einmal fragen' }))
  // The question never reached the server, so it is asked anew.
  await waitFor(() => expect(sent()).toBe(1))
  expect(screen.queryByText('Angehalten.')).toBeNull()
  stopAnswer(id)
})

it('replaces a stopped answer that the server has stored', async () => {
  const user = userEvent.setup()
  const id = await chatNamed('Garantie')
  await open(`/chat/${id}`)
  await user.type(await screen.findByRole('textbox', { name: 'Frag weiter' }), 'Und die Stromrechnung?{Enter}')
  await screen.findAllByText(/Dazu/)
  const before = (await api.chats.get(id)).messages.length
  await user.click(screen.getByRole('button', { name: 'Anhalten' }))
  await waitFor(async () => expect((await api.chats.get(id)).messages.at(-1)?.stopped).toBe(true))
  await user.click(await screen.findByRole('button', { name: 'Noch einmal fragen' }))
  await waitFor(() => expect(screen.queryByText('Angehalten.')).toBeNull())
  await waitFor(async () => expect((await api.chats.get(id)).messages).toHaveLength(before + 1), { timeout: 4000 })
  expect((await api.chats.get(id)).messages.at(-1)?.stopped).toBe(false)
  expect(sent()).toBe(1)
  expect(server.requests).toContain(`POST /api/v1/chats/${id}/regenerate`)
  expect(screen.getAllByText('Und die Stromrechnung?')).toHaveLength(1)
})

it('says what went wrong and offers another try', async () => {
  const user = userEvent.setup()
  const id = await chatNamed('Garantie')
  vi.spyOn(api.chats, 'send').mockRejectedValueOnce(new ApiError(429, 'rate_limited', ''))
  await open(`/chat/${id}`)
  await user.type(await screen.findByRole('textbox', { name: 'Frag weiter' }), 'Garantieschein{Enter}')
  expect(await screen.findByText(/zu viel zu tun/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Noch einmal fragen' }))
  await waitFor(() => expect(screen.getAllByRole('list', { name: 'Quellen' })).toHaveLength(2), { timeout: 4000 })
  // The failed attempt is gone, the question stands there once.
  expect(screen.queryByText(/zu viel zu tun/)).toBeNull()
  expect(screen.getAllByText('Garantieschein')).toHaveLength(1)
})

it('does not offer to ask about a document without AI', async () => {
  const doc = (await api.documents.list({ ai: 'none' })).items[0]
  await open(`/chat?documentId=${doc?.id}&q=Worum`)
  expect(await screen.findByText('Das darf ich nicht lesen')).toBeTruthy()
  expect(screen.getByRole<HTMLTextAreaElement>('textbox').disabled).toBe(true)
  expect(server.requests.some((r) => r.startsWith('POST /api/v1/chats'))).toBe(false)
  queryClient.clear()
})

it.each([
  ['ai_unavailable', /antwortet gerade nicht/],
  ['unavailable', /kein KI-Dienst eingerichtet/],
])('explains %s from the stream', async (code, text) => {
  const user = userEvent.setup()
  const id = await chatNamed('Garantie')
  vi.spyOn(api.chats, 'send').mockImplementationOnce((_id, _q, on) => {
    on.onError?.(code)
    return Promise.resolve()
  })
  await open(`/chat/${id}`)
  await user.type(await screen.findByRole('textbox', { name: 'Frag weiter' }), `Und ${code}?{Enter}`)
  expect(await screen.findByText(text)).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Noch einmal fragen' })).toBeTruthy()
})

it('rests kindly when the limit is reached', async () => {
  const me = (await api.ai.costs()).items[0]
  await api.ai.person(me.userId!, { capMode: 'own', cap: 0 })
  await open('/chat?q=Garantieschein')
  expect(await screen.findByText('Für diesen Monat habe ich genug geantwortet')).toBeTruthy()
  expect(screen.getByRole<HTMLTextAreaElement>('textbox').disabled).toBe(true)
  expect(server.requests.some((r) => r.startsWith('POST /api/v1/chats'))).toBe(false)
  queryClient.clear()
})

it('keeps the draft and the running answer while everything is loaded again', async () => {
  const user = userEvent.setup()
  const id = await chatNamed('Garantie')
  await open(`/chat/${id}`)
  const field = await screen.findByRole('textbox')
  const before = await api.chats.get(id)
  const answered = { ...before, messages: [...before.messages, m('user', 'Wie lange?'), m('assistant', 'Zwei Jahre.')] }
  let on!: ChatStreamHandlers
  let end!: () => void
  vi.spyOn(api.chats, 'send').mockImplementation((_id, _q, handlers) => ((on = handlers), new Promise<void>((r) => (end = r))))
  await user.type(field, 'Wie lange?{Enter}')
  await waitFor(() => expect(on).toBeTruthy())
  act(() => on.onDelta?.('Zwei Ja'))
  await user.type(field, 'Entwurf')

  // This reload starts before the answer is stored and comes back after it.
  let stale!: () => void
  const get = vi.spyOn(api.chats, 'get').mockImplementationOnce(() => new Promise((r) => (stale = () => r(before)))).mockResolvedValue(answered)
  act(() => void queryClient.invalidateQueries())
  await waitFor(() => expect(get).toHaveBeenCalledTimes(1))
  expect(screen.getByText('Zwei Ja')).toBeTruthy()
  on.onDone?.(answered.messages.at(-1)!)
  end()
  stale()
  expect(await screen.findByText('Zwei Jahre.')).toBeTruthy()
  await waitFor(() => expect(queryClient.isFetching()).toBe(0))
  expect(screen.getByText('Zwei Jahre.')).toBeTruthy()
  expect(screen.getByRole('textbox')).toBe(field)
  expect((field as HTMLTextAreaElement).value).toBe('Entwurf')
})
