import { render } from '@testing-library/react'
import { createElement } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { Me } from '@/api'

// Every test ends a session, and that is final for a page: each gets fresh modules.
async function signedIn() {
  vi.resetModules()
  await (await import('@/i18n')).initI18n('de')
  const server = await import('@/test/mock-server')
  server.useMockServer()
  const session = await import('./session')
  const { api, keys, queries } = await import('@/api')
  const me = await session.queryClient.fetchQuery(queries.me())
  await session.acceptMe(me)
  const ended = vi.fn()
  session.handleSignedOut(ended)
  session.watchUser()
  return { ...session, api, keys, queries, me, ended }
}
const tell = (me: Me | null) => window.dispatchEvent(new StorageEvent('storage', { key: 'af-me', newValue: me && JSON.stringify(me) }))
const other = (me: Me): Me => ({ ...me, user: { ...me.user, id: 'somebody-else' } })

/** The next request finds no session. */
const refuse = (status = 401, code = 'unauthorized') => vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response(JSON.stringify({ error: { code, message: '' } }), { status }))

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

it('leaves nothing of the user when the session is over', async () => {
  const { queryClient, queries, keys, api, ended } = await signedIn()
  const { answers, ask } = await import('@/pages/chat/answers')
  let signal: AbortSignal | undefined
  vi.spyOn(api.chats, 'send').mockImplementation((_id, _input, _on, s) => new Promise((_, reject) => {
    signal = s
    s?.addEventListener('abort', () => reject(new Error('aborted')))
  }))
  void ask(queryClient, 'c1', 'Was kostet der Strom?')
  await vi.waitFor(() => expect(signal).toBeDefined())
  sessionStorage.setItem('aktenfuchs:closed-tips', '["a"]')
  refuse()
  await queryClient.fetchQuery(queries.tips()).catch(() => undefined)
  await vi.waitFor(() => expect(ended).toHaveBeenCalledWith('expired'))
  expect(signal?.aborted).toBe(true)
  expect(answers.get().size).toBe(0)
  expect(queryClient.getQueryData(keys.me())).toBeUndefined()
  expect(localStorage.getItem('af-me')).toBeFalsy()
  expect(sessionStorage.length).toBe(0)
})

it('follows another tab that signed out or changed the user', async () => {
  let s = await signedIn()
  tell(s.me)
  tell(null)
  await vi.waitFor(() => expect(s.ended).toHaveBeenCalledWith('out'))
  s = await signedIn()
  tell(other(s.me))
  await vi.waitFor(() => expect(s.ended).toHaveBeenCalledWith('other'))
})

it('starts with the last profile while the server is without its database', async () => {
  const s = await signedIn()
  s.queryClient.clear()
  const { ApiError } = await import('@/api')
  vi.spyOn(s.api.me, 'get').mockRejectedValue(new ApiError(503, 'try_later', ''))
  expect((await s.loadMe()).user.id).toBe(s.me.user.id)
})

it('notices that the server knows somebody else', async () => {
  const s = await signedIn()
  await s.queryClient.fetchQuery({ queryKey: s.keys.me(), queryFn: () => other(s.me), staleTime: 0 })
  await vi.waitFor(() => expect(s.ended).toHaveBeenCalledWith('other'))
  expect(localStorage.getItem('af-me')).not.toBeNull()
})

it('says on the login page only that the password is wrong', async () => {
  const s = await signedIn()
  s.queryClient.clear()
  await expect(s.api.auth.local({ email: 'mara@example.org', password: 'x' })).rejects.toMatchObject({ code: 'unauthorized' })
  await new Promise((resolve) => setTimeout(resolve, 80))
  expect(s.ended).not.toHaveBeenCalled()
})

it('goes to the waiting page when somebody has to be let in again', async () => {
  const { queryClient, queries, ended } = await signedIn()
  refuse(403, 'approval_pending')
  await queryClient.fetchQuery(queries.tips()).catch(() => undefined)
  await vi.waitFor(() => expect(ended).toHaveBeenCalledWith('waiting'))
  expect(localStorage.getItem('af-me')).toBeFalsy()
})

it('keeps the page while there is something typed on it, and goes on after the same person has signed in again', async () => {
  const s = await signedIn()
  const { ApiError } = await import('@/api')
  const { keepDrafts } = await import('./unsaved')
  let text = 'half a sentence'
  keepDrafts(() => text !== '')
  const { toastError, Toaster } = await import('@/ui/toast')
  const { container } = render(createElement(Toaster))
  // Not through a query: every request counts, whoever makes it.
  refuse()
  await s.api.tips.list().catch(toastError)
  await vi.waitFor(() => expect(s.signInAgain.get()).toBe(true))
  expect(s.queryClient.getQueryData(s.keys.me())).toBeDefined()
  expect(container.textContent).toContain('nicht mehr angemeldet')
  expect(localStorage.getItem('af-me')).toBe('') // a start without a connection does not show the profile

  // Not yet, then in another tab.
  const me = vi.spyOn(s.api.me, 'get').mockRejectedValueOnce(new ApiError(401, 'unauthorized', ''))
  await expect(s.resumeSession()).rejects.toMatchObject({ code: 'unauthorized' })
  expect(s.signInAgain.get()).toBe(true)
  tell(s.me)
  await vi.waitFor(() => expect(s.signInAgain.get()).toBe(false))
  expect(s.ended).not.toHaveBeenCalled()
  await vi.waitFor(() => expect(container.textContent).not.toContain('nicht mehr angemeldet'))

  refuse()
  await s.api.tips.list().catch(() => undefined)
  await vi.waitFor(() => expect(s.signInAgain.get()).toBe(true))
  me.mockResolvedValueOnce(other(s.me))
  await s.resumeSession()
  expect(s.ended).toHaveBeenCalledWith('other')
  text = ''
})

it('keeps the text also when another tab notices first, but not when somebody signs out there', async () => {
  const s = await signedIn()
  const { keepDrafts } = await import('./unsaved')
  keepDrafts(() => true)
  window.dispatchEvent(new StorageEvent('storage', { key: 'af-me', newValue: '' }))
  await vi.waitFor(() => expect(s.signInAgain.get()).toBe(true))
  expect(s.ended).not.toHaveBeenCalled()
  tell(null)
  await vi.waitFor(() => expect(s.ended).toHaveBeenCalledWith('out'))
})
