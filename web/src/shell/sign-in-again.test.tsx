import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError } from '@/api'
import { acceptMe, signInAgain } from '@/app/session'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { SignInAgain } from './sign-in-again'

beforeEach(() => void useMockServer())

it('asks to sign in again in another tab and goes on by itself when the person comes back', async () => {
  await acceptMe(await api.me.get())
  await renderWithApp(<SignInAgain />)
  const me = vi.spyOn(api.me, 'get').mockRejectedValue(new ApiError(401, 'unauthorized', ''))
  act(() => signInAgain.set(true))
  const link = await screen.findByRole('link', { name: 'In neuem Tab anmelden' })
  expect(link.getAttribute('target')).toBe('_blank')
  expect(screen.queryByText(/noch nicht wieder angemeldet/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Ich bin angemeldet, weiter' }))
  expect(await screen.findByText(/noch nicht wieder angemeldet/)).toBeTruthy()
  me.mockRestore()
  window.dispatchEvent(new Event('focus'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(signInAgain.get()).toBe(false)
})
