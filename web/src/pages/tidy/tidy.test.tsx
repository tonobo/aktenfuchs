import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import { TidyPage } from './index'

let requests: string[]
let stacks: ReturnType<typeof useMockServer>['stacks']
beforeEach(() => {
  ;({ requests, stacks } = useMockServer())
})
const proposed = async () => (await api.stacks.list()).open[0]

it('joins what was proposed', async () => {
  const user = userEvent.setup()
  const { documents: docs } = await proposed()
  await renderPage(['/tidy'], TidyPage, '/tidy')
  expect(await screen.findByText('Seite 4 fehlt.')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Zusammenfügen' }))
  expect(await screen.findByText('Hier ist nichts zu tun')).toBeTruthy()
  expect((await api.documents.get(docs[0].id)).status).toBe('part')
})

it('leaves a page out', async () => {
  const user = userEvent.setup()
  const { documents: docs } = await proposed()
  await renderPage(['/tidy'], TidyPage, '/tidy')
  await user.click(await screen.findByRole('button', { name: 'Ändern' }))
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.queryByLabelText('Dokument hinzufügen')).toBeNull()
  await user.click(dialog.getByRole('button', { name: `„${docs[1].title}“ entfernen` }))
  await user.click(dialog.getByRole('button', { name: '2 Dokumente zusammenfügen' }))
  await waitFor(async () => expect((await api.documents.get(docs[2].id)).status).toBe('part'))
  expect((await api.documents.get(docs[1].id)).status).toBe('filed')
})

it('does not ask again after a no', async () => {
  const user = userEvent.setup()
  const { id } = await proposed()
  await renderPage(['/tidy'], TidyPage, '/tidy')
  await user.click(await screen.findByRole('button', { name: 'Nein' }))
  expect(await screen.findByText('Hier ist nichts zu tun')).toBeTruthy()
  expect(requests).toContain(`POST /api/v1/stacks/${id}/refuse`)
})

it('joins all likely ones at once, and takes them apart again', async () => {
  const user = userEvent.setup()
  const { items } = await api.documents.list({ limit: 50 })
  const own = items.filter((d) => d.status === 'filed' && d.access.owner).slice(-4)
  const part = ({ id, title, pageCount, mime }: (typeof own)[number]) => ({ id, title, pageCount, mime })
  const first = stacks().open[0]
  const more = { ...first, id: 's2', missing: [], documents: own.filter((d) => !first.documents.some((x) => x.id === d.id)).slice(0, 2).map(part) }
  stacks().open.push(more)
  await renderPage(['/tidy'], TidyPage, '/tidy')
  await user.click(await screen.findByRole('button', { name: 'Alle 2 wahrscheinlichen zusammenfügen' }))
  await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  await waitFor(async () => expect((await api.documents.get(more.documents[0].id)).status).toBe('filed'))
  await waitFor(async () => expect((await api.documents.get(first.documents[0].id)).status).toBe('filed'))
  expect(requests.filter((r) => r.endsWith('/undo'))).toHaveLength(2)
  await waitFor(async () => expect((await api.stacks.list()).open).toHaveLength(2))
})
