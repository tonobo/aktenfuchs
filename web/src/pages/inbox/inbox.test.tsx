import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { InboxPage } from './index'

let requests: string[]
beforeEach(() => {
  vi.restoreAllMocks()
  requests = useMockServer().requests
  Element.prototype.scrollIntoView = () => undefined
})

async function open() {
  const root = createRootRoute()
  const inbox = createRoute({ getParentRoute: () => root, path: '/inbox', component: () => <><InboxPage /><Toaster /></> })
  const other = ['/documents/$documentId', '/upload', '/camera'].map((path) => createRoute({ getParentRoute: () => root, path, component: () => null }))
  const router = createRouter({ routeTree: root.addChildren([inbox, ...other]), history: createMemoryHistory({ initialEntries: ['/inbox'] }) })
  await renderWithApp(<RouterProvider router={router as never} />)
  await title('Stromrechnung November')
}
/** The open card is the one with the title in a field. */
const title = (value: string) => waitFor(() => expect(screen.getByLabelText<HTMLTextAreaElement>('Titel').value).toBe(value))
const strom = async () => (await api.documents.list({ status: 'filed' })).items.find((d) => d.title === 'Stromrechnung November')

it('files with Enter, opens the next card, and undo brings the suggestions back', async () => {
  await open()
  fireEvent.keyDown(document.body, { key: 'Enter' })
  await title('Einladung zum Elternabend')
  await waitFor(async () => expect((await strom())?.tags.map((t) => t.name)).toEqual(['Nebenkosten']))
  await userEvent.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  await title('Stromrechnung November')
  const back = (await api.documents.list({ status: 'inbox' })).items.find((d) => d.title === 'Stromrechnung November')
  expect(back?.tags).toEqual([])
  expect(back?.suggestedTags.map((t) => t.name)).toEqual(['Nebenkosten'])
})

it('never confirms a suggested tag that was refused', async () => {
  await open()
  const suggested = screen.getByRole('list', { name: 'Vorgeschlagen:' })
  await userEvent.click(within(suggested).getByRole('button', { name: 'Entfernen' }))
  fireEvent.keyDown(document.body, { key: 'Enter' })
  await waitFor(async () => expect((await strom())?.tags).toEqual([]))
})

it('saves a corrected amount before filing and keeps the other details', async () => {
  await open()
  const amount = screen.getByLabelText('Betrag')
  await userEvent.clear(amount)
  await userEvent.type(amount, '1.089,9')
  await userEvent.click(screen.getByRole('button', { name: 'Passt' }))
  await waitFor(async () => expect((await strom())?.facts.find((f) => f.key === 'gross')).toMatchObject({ value: '1089.90', currency: 'EUR', source: 'user' }))
  expect((await strom())?.facts.some((f) => f.key === 'invoice_number' && f.source === 'ai')).toBe(true)
  const writes = requests.filter((r) => /^(PUT|POST)/.test(r)).map((r) => r.replace(/.*\//, ''))
  expect(writes).toEqual(['facts', 'file'])
})

it('moves with J and K, and Enter leaves an unreadable document alone', async () => {
  await open()
  for (let i = 0; i < 5; i++) fireEvent.keyDown(document.body, { key: 'j' })
  await title('Kontoauszug 11/2026')
  fireEvent.keyDown(document.body, { key: 'Enter' })
  await title('Kontoauszug 11/2026')
  expect(screen.getByLabelText('Passwort der Datei')).toBeTruthy()
  fireEvent.keyDown(document.body, { key: 'k' })
  await title('befund_2026_scan')
  expect(requests.some((r) => r.endsWith('/file'))).toBe(false)
})

it('shares a suggestion with one tap and takes it back', async () => {
  await open()
  await screen.findByText('Betrifft auch Eltern')
  expect(await screen.findByText('Dann sieht es auch Jannis Winterfeld.')).toBeTruthy()
  await userEvent.click(screen.getByRole('button', { name: 'Teilen' }))
  await screen.findByText('Geteilt mit Eltern')
  const undos = screen.getAllByRole('button', { name: 'Rückgängig' }) // Toasts of earlier tests may still be there.
  await userEvent.click(undos[undos.length - 1])
  await waitFor(() => expect(screen.queryByText('Geteilt mit Eltern')).toBeNull())
})

it('selects the title with E, and Z undoes filing', async () => {
  await open()
  fireEvent.keyDown(document.body, { key: 'e' })
  const field = screen.getByLabelText<HTMLTextAreaElement>('Titel')
  expect(document.activeElement).toBe(field)
  expect([field.selectionStart, field.selectionEnd]).toEqual([0, field.value.length])
  field.blur()
  fireEvent.keyDown(document.body, { key: 'Enter' })
  await title('Einladung zum Elternabend')
  await waitFor(async () => expect(await strom()).toBeTruthy())
  fireEvent.keyDown(document.body, { key: 'z' })
  await title('Stromrechnung November')
})
