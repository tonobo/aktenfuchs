import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { DeadlinesPage } from './index'
import { testRouter } from './test-router'

let requests: string[]
beforeEach(() => {
  ;({ requests } = useMockServer())
})
const open = () => renderWithApp(testRouter(() => <><DeadlinesPage /><Toaster /></>).element)

it('ticks a deadline off at once and takes it back with undo', async () => {
  const user = userEvent.setup()
  await open()
  const name = 'Zahlung fällig, „Jahresbeitrag Musikschule“: als erledigt abhaken'
  await user.click(await screen.findByRole('button', { name }))
  await waitFor(() => expect(screen.queryByRole('button', { name })).toBeNull())
  await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  expect(await screen.findByRole('button', { name })).toBeTruthy()
  await waitFor(() => expect(requests.filter((r) => r.startsWith('PATCH /api/v1/deadlines/'))).toHaveLength(2))
})

it('asks for a document before it creates a reminder', async () => {
  const user = userEvent.setup()
  await open()
  await user.click(await screen.findByRole('button', { name: 'Erinnerung' }))
  await user.click(await screen.findByRole('button', { name: 'Erinnern' }))
  expect((await screen.findByRole('alert')).textContent).toBe('Such ein Dokument aus.')
  await user.type(screen.getByRole('searchbox'), 'Mietvertrag')
  await user.click(await screen.findByRole('button', { name: /^Mietvertrag/ }))
  await user.click(screen.getByRole('button', { name: 'Erinnern' }))
  await waitFor(() => expect(requests).toContain('POST /api/v1/deadlines'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

it('changes and deletes a reminder, with undo', async () => {
  const user = userEvent.setup()
  const doc = (await api.documents.list({ limit: 1 })).items[0]
  await api.deadlines.create({ documentId: doc.id, date: '2090-01-01', note: 'Zähler ablesen' })
  await open()
  await screen.findByText('Zähler ablesen')
  const edit = { name: `Erinnerung zu „${doc.title}“ ändern` }
  await user.click(screen.getByRole('button', edit))
  const note = await screen.findByRole('textbox', { name: 'Woran?' })
  await user.clear(note)
  await user.type(note, 'Zähler melden')
  await user.click(screen.getByRole('button', { name: 'Speichern' }))
  await screen.findByText('Zähler melden')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await user.click(screen.getByRole('button', edit))
  await user.click(await screen.findByRole('button', { name: 'Löschen' }))
  await waitFor(() => expect(screen.queryByText('Zähler melden')).toBeNull())
  await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  expect(await screen.findByText('Zähler melden')).toBeTruthy()
})
