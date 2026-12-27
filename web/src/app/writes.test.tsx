import { act, screen, waitFor } from '@testing-library/react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError, infinite } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { useDocumentActions } from './document-actions'
import { hasUnsaved, wouldLose } from './unsaved'
import { useSlowWrites } from './writes'

beforeEach(() => {
  vi.restoreAllMocks()
  useMockServer()
})
afterEach(() => void vi.useRealTimers())

function Inbox() {
  useSlowWrites()
  const { file } = useDocumentActions()
  const { data } = useInfiniteQuery(infinite.documents({ status: 'inbox' }))
  const docs = data?.pages.flatMap((p) => p.items).filter((d) => d.status === 'inbox') ?? []
  return <>{docs.map((d) => <article key={d.id}><button onClick={() => file(d.id)}>file {d.title}</button></article>)}<Toaster /></>
}
const buttons = () => screen.queryAllByRole('button', { name: /^file / })
const click = async (name: string) => {
  act(() => screen.getByRole('button', { name }).click())
  await waitFor(() => expect(screen.queryByRole('button', { name })).toBeNull())
}

it('holds the page while a change that it shows as done waits behind another one, and says so when it takes long', async () => {
  const refuse: ((err: unknown) => void)[] = []
  const sent = vi.spyOn(api.documents, 'file').mockImplementation(() => new Promise((_, reject) => void refuse.push(reject)))
  vi.useFakeTimers({ shouldAdvanceTime: true })
  await renderWithApp(<Inbox />)
  await waitFor(() => expect(buttons().length).toBeGreaterThan(1))
  const [first, second] = buttons().map((b) => b.textContent)
  expect(wouldLose()).toBe(false)
  await click(first)
  expect(wouldLose()).toBe(false) // has just left, and arrives also if the page is closed
  await click(second)
  expect(sent).toHaveBeenCalledTimes(1)
  expect(wouldLose()).toBe(true)
  expect(hasUnsaved()).toBe(false) // going to another page of the app loses nothing
  await act(() => vi.advanceTimersByTimeAsync(2500))
  expect(screen.getByText(/^2 Änderungen sind noch unterwegs/)).toBeTruthy()

  // The first one fails: it comes back, the second stays away and gets its turn.
  act(() => refuse[0](new ApiError(0, 'offline', '')))
  await screen.findByRole('button', { name: first })
  expect(screen.queryByRole('button', { name: second })).toBeNull()
  await waitFor(() => expect(sent).toHaveBeenCalledTimes(2))
  act(() => refuse[1](new ApiError(0, 'offline', '')))
  await screen.findByRole('button', { name: second })
  await waitFor(() => expect(screen.queryByText(/noch unterwegs/)).toBeNull())
  expect(wouldLose()).toBe(false)
})
