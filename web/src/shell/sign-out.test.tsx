import { fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '@/api'
import * as upload from '@/lib/upload'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { SignOutDialogs, useSignOut } from './sign-out'

vi.mock('@/lib/upload', async (original) => ({ ...(await original<typeof upload>()), useUploads: vi.fn(() => []), sendAllUploads: vi.fn(), discardUploads: vi.fn() }))

function Page() {
  const { signOut } = useSignOut()
  return <><button type="button" onClick={signOut}>raus</button><SignOutDialogs /></>
}
const logout = vi.fn(() => Promise.resolve(undefined))
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))

beforeEach(async () => {
  vi.clearAllMocks()
  useMockServer()
  vi.spyOn(api.auth, 'logout').mockImplementation(logout)
  vi.mocked(upload.useUploads).mockReturnValue([{ id: '1', state: 'waiting', filename: 'a.pdf' }] as never)
  await renderWithApp(<Page />)
  await click('raus')
})

// Signing out ends with a new page, so nothing closes the dialog by itself.
afterEach(async () => {
  fireEvent.keyDown(await screen.findByRole('dialog'), { key: 'Escape' })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

it('asks about waiting files and stays when they cannot be sent', async () => {
  vi.mocked(upload.sendAllUploads).mockResolvedValue(1)
  expect(await screen.findByRole('dialog', { name: 'Es warten noch Dateien' })).toBeTruthy()
  expect(logout).not.toHaveBeenCalled()
  await click('Jetzt senden und abmelden')
  expect(await screen.findByText(/ließ sich nicht senden/)).toBeTruthy()
  expect(logout).not.toHaveBeenCalled()
  vi.mocked(upload.sendAllUploads).mockResolvedValue(0)
  await click('Jetzt senden und abmelden')
  await waitFor(() => expect(logout).toHaveBeenCalledOnce())
})

it('keeps the files on demand', async () => {
  await click('Für mich aufheben und abmelden')
  await waitFor(() => expect(logout).toHaveBeenCalledOnce())
  expect(upload.discardUploads).not.toHaveBeenCalled()
  expect(upload.sendAllUploads).not.toHaveBeenCalled()
})

it('discards them on demand', async () => {
  await click('Verwerfen und abmelden')
  await waitFor(() => expect(logout).toHaveBeenCalledOnce())
  expect(upload.discardUploads).toHaveBeenCalledOnce()
})
