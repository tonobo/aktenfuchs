import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { api, ApiError, keys, type ChatAction, type ChatDetail, type ChatMessage, type ChatStreamHandlers } from '@/api'
import { queryClient } from '@/app/session'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import { withBroken } from './answers'
import { ChatPage } from './index'

let server: ReturnType<typeof useMockServer>
beforeEach(() => {
  vi.restoreAllMocks()
  server = useMockServer()
  window.scrollTo = () => undefined
})
const open = (url: string) => renderPage(['/chat', '/chat/$chatId'], ChatPage, url)
const chatNamed = async (title: string) => (await api.chats.list()).items.find((c) => c.title.startsWith(title))?.id ?? ''
const decided = () => server.requests.filter((r) => r.includes('/actions/'))

const action = (more: Partial<ChatAction> = {}): ChatAction => ({ id: 'a1', kind: 'remove_documents', op: 'trash', summary: '„Miete“ kommt in den Papierkorb.', state: 'open', documents: [], count: 1, failed: [], canUndo: false, ask: false, ...more })
const said = (role: ChatMessage['role'], content: string, actions: ChatAction[] = []): ChatMessage => ({ id: `${role}-${content}`, role, content, citations: [], toolCalls: [], actions, excludedNoAi: 0, createdAt: '' })
/** A chat with these actions at its only answer. */
async function show(actions: ChatAction[], more: Partial<ChatDetail> = {}) {
  const id = await chatNamed('Garantie')
  const chat = { ...(await api.chats.get(id)), mode: 'ask' as const, messages: [said('user', 'Frage'), said('assistant', 'Antwort', actions)], ...more }
  vi.spyOn(api.chats, 'get').mockResolvedValue(chat)
  await open(`/chat/${id}`)
  return screen.findByRole('list', { name: 'Änderungen' })
}
const rows = (list: HTMLElement) => [...list.children] as HTMLElement[]

describe('cards', () => {
  it.each<[string, Partial<ChatAction>, RegExp[]]>([
    ['done', { state: 'done', canUndo: true }, [/Erledigt/, /Rückgängig/]],
    ['rejected', { state: 'rejected' }, [/Nicht gemacht/]],
    ['undone', { state: 'undone' }, [/Rückgängig gemacht/]],
    ['running after a reload', { state: 'running' }, [/Nicht klar, wie es ausgegangen ist/]],
    ['changed', { state: 'failed', error: 'changed' }, [/Hat nicht geklappt/, /Inzwischen hat sich etwas geändert\. Frag Fips noch einmal\./]],
    ['failed for a known reason', { state: 'failed', error: 'forbidden' }, [/Dafür fehlt dir die Berechtigung/]],
    ['failed for all', { state: 'failed', error: 'forbidden', count: 2, failed: [{ id: '1', code: 'forbidden' }, { id: '2', code: 'forbidden' }] }, [/Dafür fehlt dir die Berechtigung/]],
    ['partly failed', { state: 'done', count: 5, failed: [{ id: '1', code: 'forbidden' }, { id: '2', code: 'forbidden' }] }, [/Zum Teil erledigt/, /2 Dokumente blieben, wie sie waren\. Dafür fehlt dir die Berechtigung\./]],
    ['not undone', { state: 'done', canUndo: true, error: 'conflict' }, [/Erledigt/, /Rückgängig machen ging nicht ganz/]],
    ['failed after a part', { state: 'failed', canUndo: true, error: 'conflict' }, [/Ein Teil davon ist schon passiert/, /Rückgängig/]],
  ])('say what became of them: %s', async (_name, more, texts) => {
    const [row] = rows(await show([action(more)]))
    for (const text of texts) expect(row.textContent).toMatch(text)
    expect(within(row).queryByRole('button', { name: 'Ja, machen' })).toBeNull()
    expect(within(row).queryAllByRole('button')).toHaveLength(more.canUndo ? 1 : 0)
    if (more.count === 2) expect(row.textContent).not.toContain('blieben')
  })

  it('link up to five documents and count the others', async () => {
    const list = await show([action({ count: 7, documents: [1, 2, 3, 4, 5].map((n) => ({ id: `d${n}`, title: `Rechnung ${n}` })) })])
    expect(within(list).getAllByRole('link').map((l) => l.getAttribute('href'))).toEqual([1, 2, 3, 4, 5].map((n) => `/documents/d${n}`))
    expect(within(list).getByText('und 2 weitere')).toBeTruthy()
  })

  it('have a heading for old and for unknown kinds', async () => {
    const list = await show([action({ id: '1', kind: 'tag_document', op: '', state: 'done' }), action({ id: '2', kind: 'create_reminder', op: '', state: 'done' }), action({ id: '3', kind: 'set_reminder', op: 'delete' }), action({ id: '4', kind: 'new_tool', op: 'x' })])
    expect(rows(list).map((r) => r.querySelector('p')?.textContent)).toEqual(['Tag setzen', 'Erinnerung anlegen', 'Erinnerung löschen', 'Änderung'])
  })

  it('stand at a question without an answer', async () => {
    const list = await show([], { messages: [said('user', 'Frage', [action({ state: 'done' })])] })
    expect(rows(list)).toHaveLength(1)
    expect(screen.getByText('Darauf kam keine Antwort.')).toBeTruthy()
  })
})

describe('deciding', () => {
  it('sends a double click once, refreshes the pages and can be undone', async () => {
    const user = userEvent.setup()
    await open(`/chat/${await chatNamed('Garantie')}`)
    const before = (await api.deadlines.list()).total
    const refreshed = vi.spyOn(queryClient, 'invalidateQueries')
    await user.dblClick(await screen.findByRole('button', { name: 'Ja, machen' }))
    expect(await screen.findByText('Erledigt')).toBeTruthy()
    expect(decided()).toEqual([expect.stringMatching(/^POST .*\/actions\/[^/]+$/)])
    expect((await api.deadlines.list()).total).toBe(before + 1)
    const touched = refreshed.mock.calls.map(([f]) => String(f?.queryKey?.[0]))
    expect(touched).toEqual(expect.arrayContaining(['documents', 'deadlines', 'tags', 'correspondents', 'shares', 'handovers', 'duplicates', 'stacks', 'tips', 'me', 'chats']))

    await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
    expect(await screen.findByText('Rückgängig gemacht')).toBeTruthy()
    expect((await api.deadlines.list()).total).toBe(before)
  })

  it('confirms all at once, but not what others see or what is gone for good', async () => {
    const user = userEvent.setup()
    const id = await chatNamed('Aufräumen')
    await open(`/chat/${id}`)
    const list = (await screen.findAllByRole('list', { name: 'Änderungen' }))[1]
    expect(within(list).getByRole('button', { name: 'Teilen' })).toBeTruthy()
    expect(within(list).getByRole('button', { name: 'Endgültig löschen' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '3 mit „Ja, machen“ bestätigen' }))
    await within(list).findByText(/Inzwischen hat sich etwas geändert/)
    await waitFor(() => expect(within(list).getAllByText('Erledigt')).toHaveLength(2))
    expect((await api.chats.get(id)).messages.at(-1)?.actions.map((a) => a.state)).toEqual(['done', 'done', 'open', 'open', 'failed', 'rejected'])
    expect(screen.queryByRole('button', { name: /bestätigen/ })).toBeNull()
  })

  it.each([[false, true], [true, false]])('offers to confirm all when each needs a look of its own: %s', async (ask, offered) => {
    const messages = [said('user', 'Frage'), said('assistant', 'Antwort', [action({ ask }), action({ id: 'a2', ask })])]
    await show([], { messages })
    expect(Boolean(screen.queryByRole('button', { name: 'Alle bestätigen' }))).toBe(offered)
  })

  it('shows what is really so when somebody else was faster', async () => {
    const user = userEvent.setup()
    const id = await chatNamed('Garantie')
    await open(`/chat/${id}`)
    const yes = await screen.findByRole('button', { name: 'Ja, machen' })
    const { id: actionId } = (await api.chats.get(id)).messages.flatMap((m) => m.actions)[0]
    await api.chats.action(id, actionId, false)
    await user.click(yes)
    expect(await screen.findByText('Nicht gemacht')).toBeTruthy()
    expect(await screen.findByRole('button', { name: 'Schließen' })).toBeTruthy()
  })
})

describe('while the answer is written', () => {
  const ask = async () => {
    const user = userEvent.setup()
    const id = await chatNamed('Kündigungsfrist')
    let on!: ChatStreamHandlers
    let fail!: (err: unknown) => void
    vi.spyOn(api.chats, 'send').mockImplementation((_id, _q, handlers) => ((on = handlers), new Promise<void>((_, r) => (fail = r))))
    await open(`/chat/${id}`)
    await user.type(await screen.findByRole('textbox'), 'Räum auf{Enter}')
    await waitFor(() => expect(on).toBeTruthy())
    return { user, id, on, fail }
  }

  it('actions come one by one, change, and stay when it breaks off', async () => {
    const { on, fail } = await ask()
    act(() => on.onAction?.(action({ state: 'running' })))
    const list = await screen.findByRole('list', { name: 'Änderungen' })
    expect(within(list).getByText('Läuft')).toBeTruthy()
    act(() => {
      on.onAction?.(action({ state: 'done' }))
      on.onAction?.(action({ id: 'a2' }))
    })
    expect(rows(list)).toHaveLength(2)
    expect(within(list).getByText('Erledigt')).toBeTruthy()
    act(() => fail(new ApiError(0, 'offline', '')))
    expect(await screen.findByText(/Verbindung ist abgerissen/)).toBeTruthy()
    expect(rows(screen.getByRole('list', { name: 'Änderungen' }))).toHaveLength(2)
  })

  it('one can be decided, and the answer goes on', async () => {
    const { user, on } = await ask()
    act(() => on.onAction?.(action()))
    vi.spyOn(api.chats, 'action').mockResolvedValue(said('user', 'Räum auf', [action({ state: 'done' })]))
    await user.click(await screen.findByRole('button', { name: 'Ja, machen' }))
    expect(await screen.findByText('Erledigt')).toBeTruthy()
    act(() => on.onDelta?.('Weiter'))
    expect(await screen.findByText('Weiter')).toBeTruthy()
    expect(screen.getByText('Erledigt')).toBeTruthy()
  })

  it('are shown once when the server knows them from the question', () => {
    const lost = { at: 0, question: 'B', message: said('assistant', 'halb', [action(), action({ id: 'a2' })]) }
    const [question, answer] = withBroken([said('user', 'B', [action({ state: 'done' })])], [lost])
    expect(question.actions).toEqual([])
    expect(answer.actions.map((a) => [a.id, a.state])).toEqual([['a1', 'done'], ['a2', 'open']])
  })
})

describe('mode', () => {
  const choose = async (user: ReturnType<typeof userEvent.setup>, from: string, to: RegExp) => {
    await user.click(await screen.findByRole('button', { name: `Was Fips darf: ${from}` }))
    await user.click(await screen.findByRole('menuitemradio', { name: to }))
  }

  it('begins with reading and is not remembered for the next chat', async () => {
    const user = userEvent.setup()
    const router = await open('/chat')
    await choose(user, 'Nur lesen', /^Bearbeiten/)
    await user.type(screen.getByRole('textbox'), 'Garantieschein{Enter}')
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/chat\/.+/))
    expect(await screen.findByRole('button', { name: 'Was Fips darf: Bearbeiten' })).toBeTruthy()
    expect((await api.chats.get(router.state.location.pathname.split('/').pop() ?? '')).mode).toBe('edit')
    await screen.findByRole('button', { name: 'Antwort kopieren' }, { timeout: 4000 })
    await act(() => router.navigate({ to: '/chat' }))
    expect(await screen.findByRole('button', { name: 'Was Fips darf: Nur lesen' })).toBeTruthy()
  })

  it('changes with the keyboard, also while an answer is written', async () => {
    const user = userEvent.setup()
    const id = await chatNamed('Garantie')
    vi.spyOn(api.chats, 'send').mockImplementation(() => new Promise(() => undefined))
    await open(`/chat/${id}`)
    await user.type(await screen.findByRole('textbox'), 'Und?{Enter}')
    await screen.findByRole('button', { name: 'Anhalten' })
    screen.getByRole('button', { name: 'Was Fips darf: Nachfragen' }).focus()
    await user.keyboard('{Enter}')
    expect((await screen.findAllByRole('menuitemradio')).map((x) => x.getAttribute('aria-checked'))).toEqual(['false', 'true', 'false', 'false'])
    await user.keyboard('{End}{Enter}')
    expect(await screen.findByRole('button', { name: 'Was Fips darf: Selbstständig' })).toBeTruthy()
    await waitFor(async () => expect((await api.chats.get(id)).mode).toBe('auto'))
  })

  it('goes back when the server refuses', async () => {
    const user = userEvent.setup()
    const id = await chatNamed('Aufräumen')
    vi.spyOn(api.chats, 'update').mockRejectedValue(new ApiError(500, 'internal', ''))
    await open(`/chat/${id}`)
    await choose(user, 'Bearbeiten', /^Nur lesen/)
    expect(await screen.findByRole('button', { name: 'Was Fips darf: Bearbeiten' })).toBeTruthy()
    expect(queryClient.getQueryData<ChatDetail>(keys.chat(id))?.mode).toBe('edit')
  })
})
