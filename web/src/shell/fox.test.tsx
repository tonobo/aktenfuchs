import { fireEvent, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { testRouter } from '@/pages/deadlines/test-router'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { BarFox } from './fox'

beforeEach(() => {
  useMockServer()
  sessionStorage.clear()
})

it('shows the tip on tap, and the next tap opens the chat', async () => {
  const { router, element } = testRouter(() => <BarFox />)
  await renderWithApp(element)
  const button = await screen.findByRole('button', { name: /Tipp/ })
  fireEvent.click(button)
  expect(await screen.findByRole('dialog', { name: 'Fips hat einen Tipp' })).toBeTruthy()
  const before = (await api.tips.list()).items.length
  fireEvent.click(screen.getByRole('button', { name: 'Nicht mehr zeigen' }))
  await waitFor(async () => expect((await api.tips.list()).items).toHaveLength(before - 1))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(router.state.location.pathname).toBe('/')
  fireEvent.click(await screen.findByRole('button', { name: 'Chat' }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/chat'))
})
