import { screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, type Me } from '@/api'
import { testRouter } from '@/pages/deadlines/test-router'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { SignInBanner } from './layout'

beforeEach(() => {
  useMockServer()
})
afterEach(() => {
  vi.restoreAllMocks()
})

async function show(signIn: Me['signIn']) {
  const me = await api.me.get()
  vi.spyOn(api.me, 'get').mockResolvedValue({ ...me, signIn })
  await renderWithApp(testRouter(() => <><p>Seite</p><SignInBanner /></>, '/documents?page=2').element)
  await screen.findByText('Seite')
}

it('asks for a new login in time and comes back to the same page', async () => {
  await show({ by: '2999-05-04T10:00:00Z', soon: true, access: true })
  expect(screen.getByRole('status').textContent).toMatch(/bis 4\. Mai 2999.* neu an.*pausieren Kalender/)
  expect(screen.getByRole('link', { name: 'Neu anmelden' }).getAttribute('href')).toBe(`/api/v1/auth/login?next=${encodeURIComponent('/documents?page=2')}`)
})

it('says that only the AI rests', async () => {
  await show({ by: '2020-05-04T10:00:00Z', soon: true, access: false })
  expect(screen.getByRole('status').textContent).toContain('Die KI pausiert, bis du dich neu anmeldest.')
})

it('says nothing long before', async () => {
  await show({ by: '2999-05-04T10:00:00Z', soon: false, access: true })
  expect(screen.queryByRole('status')).toBeNull()
})
