import { act, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError, type Waiting } from '@/api'
import { queryClient } from '@/app/session'
import { QueryClientProvider } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import { WaitingScreen } from './waiting'

vi.mock('@tanstack/react-router', async (original) => ({ ...(await original<object>()), getRouteApi: () => ({ useSearch: () => ({ next: '/documents/1?page=2' }) }) }))

const answer: Waiting = { waiting: true, name: 'Tilda', email: 'tilda@example.org', admins: ['Mara', 'Jannis'], byGroup: false }
const replace = vi.fn()

beforeEach(() => {
  vi.restoreAllMocks()
  replace.mockClear()
  queryClient.clear()
  vi.stubGlobal('location', { ...window.location, replace })
})
const show = () => render(<QueryClientProvider client={queryClient}><WaitingScreen /></QueryClientProvider>)

it('names who can let people in, and goes on when that happened', async () => {
  const ask = vi.spyOn(api.auth, 'waiting').mockResolvedValue(answer)
  show()
  expect(await screen.findByRole('heading', { name: 'Mara oder Jannis muss dich noch freischalten' })).toBeTruthy()
  expect(replace).not.toHaveBeenCalled()
  ask.mockResolvedValue({ ...answer, waiting: false })
  await act(() => queryClient.refetchQueries())
  await waitFor(() => expect(replace).toHaveBeenCalledWith('/documents/1?page=2'))
})

it('leads to a new sign-in when a group decides, and when the session is over', async () => {
  const ask = vi.spyOn(api.auth, 'waiting').mockResolvedValue({ ...answer, byGroup: true })
  show()
  expect((await screen.findByRole('link', { name: 'Noch einmal anmelden' })).getAttribute('href')).toContain('/auth/login?next=%2Fdocuments%2F1%3Fpage%3D2')
  ask.mockRejectedValue(new ApiError(401, 'unauthorized', ''))
  await act(() => queryClient.refetchQueries())
  await waitFor(() => expect(replace).toHaveBeenCalledWith('/login?next=%2Fdocuments%2F1%3Fpage%3D2'))
})
