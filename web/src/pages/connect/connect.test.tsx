import { cleanup, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { testRouter } from '../deadlines/test-router'
import { ConnectPage } from './index'
import { hostOf, leave } from './leave'

const replace = vi.fn()
beforeEach(() => {
  useMockServer()
  replace.mockReset()
  vi.spyOn(window.location, 'replace').mockImplementation(replace)
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

async function open(request: string) {
  await renderWithApp(testRouter(() => <ConnectPage />, `/mcp/connect?request=${request}`).element)
  return userEvent.setup()
}

it('says who gets access and what they may do, and goes back with a code', async () => {
  const user = await open('claude')
  expect(await screen.findByRole('heading', { name: 'Darf „Claude“ deine Dokumente lesen?' })).toBeTruthy()
  expect(screen.getByText('claude.ai')).toBeTruthy()
  expect(replace).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Erlauben' }))
  await waitFor(() => expect(replace).toHaveBeenCalledWith('https://claude.ai/callback?code=afx_demo'))
  expect((await api.connectedApps.list()).items[0]).toMatchObject({ name: 'Claude', tenants: null })
})

it('limits an app to the chosen owners, and wants at least one', async () => {
  const user = await open('claude')
  const [first, ...others] = await screen.findAllByRole('checkbox')
  await user.click(first)
  await user.click(screen.getByRole('button', { name: 'Erlauben' }))
  await waitFor(() => expect(replace).toHaveBeenCalled())
  expect((await api.connectedApps.list()).items[0].tenants).toHaveLength(others.length)
  cleanup()
  await open('claude')
  for (const box of await screen.findAllByRole('checkbox')) await user.click(box)
  expect((screen.getByRole<HTMLButtonElement>('button', { name: 'Erlauben' })).disabled).toBe(true)
})

it('does not promise later archives to an app without saying so', async () => {
  const me = await api.me.get()
  vi.spyOn(api.me, 'get').mockResolvedValue({ ...me, tenants: me.tenants.filter((x) => x.id === me.user.personalTenantId) })
  const decide = vi.spyOn(api.connect, 'decide')
  const user = await open('claude')
  expect(await screen.findByText(/Kommen später Gruppen oder andere Archive dazu, gehören sie nicht dazu/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Erlauben' }))
  await waitFor(() => expect(replace).toHaveBeenCalled())
  expect(decide).toHaveBeenCalledWith({ request: 'claude', allow: true, tenants: [me.user.personalTenantId] })
})

it('takes no for an answer', async () => {
  const user = await open('stranger')
  expect(await screen.findByText('claude-login.example')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Ablehnen' }))
  await waitFor(() => expect(replace).toHaveBeenCalledWith('https://claude-login.example/callback?error=access_denied'))
})

it('goes nowhere by itself when something is wrong', async () => {
  const user = await open('broken')
  const back = await screen.findByRole('button', { name: 'Zurück zu app.example' })
  expect(replace).not.toHaveBeenCalled()
  await user.click(back)
  expect(replace).toHaveBeenCalledWith('https://app.example/callback?error=invalid_request')
  cleanup()
  await open('redirect')
  expect(await screen.findByText(/die nicht zu ihr gehört/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: /Zurück/ })).toBeNull()
})

it('never follows an address that runs something here', () => {
  for (const bad of ['javascript:alert(1)', 'data:text/html,x', 'blob:x', 'nothing']) leave(bad)
  expect(replace).not.toHaveBeenCalled()
  leave('cursor://anysphere.cursor-mcp/oauth/callback?code=x')
  expect(replace).toHaveBeenCalledOnce()
  expect([hostOf('http://localhost:1234/x'), hostOf('cursor://x/y'), hostOf('x')]).toEqual(['localhost', 'cursor://', ''])
})
