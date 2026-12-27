import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it } from 'vitest'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import { CommandPalette } from './index'
import { looksLikeQuestion, matches } from './items'

beforeEach(() => void useMockServer())
const open = () => renderPage(['/'], () => <CommandPalette open onOpenChange={() => undefined} />, '/')

describe('text', () => {
  it.each(['Wie viel Strom haben wir bezahlt', 'Kündigungsfrist?', 'when is the rent due'])('"%s" is a question', (q) => expect(looksLikeQuestion(q)).toBe(true))
  it.each(['Strom', 'Stadtwerke Rechnung 2025', 'was', '?', 'hat Rechnung'])('"%s" is not', (q) => expect(looksLikeQuestion(q)).toBe(false))
  it('matches the beginnings of words', () => {
    expect(matches('Dunkle Darstellung', 'dar dun')).toBe(true)
    expect(matches('Übersicht', 'uber')).toBe(true)
    expect(matches('Archiv', 'chiv')).toBe(false)
  })
})

it('searches with Enter and asks the fox when it is a question', async () => {
  const user = userEvent.setup()
  const router = await open()
  await user.type(screen.getByRole('combobox'), 'Strom{Enter}')
  await waitFor(() => expect(router.state.location.href).toBe('/search?q=Strom'))
})

it('sends a question to the chat', async () => {
  const user = userEvent.setup()
  const router = await open()
  await user.type(screen.getByRole('combobox'), 'Was kostet Strom?{Enter}')
  await waitFor(() => expect(router.state.location.pathname).toBe('/chat'))
  expect(router.state.location.search).toEqual({ q: 'Was kostet Strom?' })
})

it('finds tags and opens the archive with them', async () => {
  const user = userEvent.setup()
  const router = await open()
  await user.type(screen.getByRole('combobox'), 'Garantie')
  const tags = await screen.findByRole('group', { name: 'Tags' }, { timeout: 3000 })
  await user.click(tags.querySelector('[role=option]') as Element)
  await waitFor(() => expect(router.state.location.pathname).toBe('/archive'))
  expect(router.state.location.search).toMatchObject({ tag: [expect.any(String)] })
})

it('lists pages by keyboard', async () => {
  const user = userEvent.setup()
  const router = await open()
  await user.type(screen.getByRole('combobox'), 'frist')
  await screen.findByRole('group', { name: 'Seiten' })
  const options = screen.getAllByRole('option')
  const at = options.findIndex((o) => o.textContent?.includes('Fristen'))
  await user.keyboard('{ArrowDown}'.repeat(at) + '{Enter}')
  await waitFor(() => expect(router.state.location.pathname).toBe('/deadlines'))
})
