import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it } from 'vitest'
import { api, type DuplicateProposal } from '@/api'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import { TidyPage } from './index'

let requests: string[]
let stacks: ReturnType<typeof useMockServer>['stacks']
let duplicates: ReturnType<typeof useMockServer>['duplicates']
let pair: DuplicateProposal
beforeEach(() => {
  ;({ requests, stacks, duplicates } = useMockServer())
  pair = duplicates()[0]
  duplicates().length = 0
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

it('shows what is equal and what differs, and puts a duplicate behind the other one', async () => {
  const user = userEvent.setup()
  stacks().open.length = 0
  duplicates().push({ ...pair, documents: [pair.documents[0], { ...pair.documents[1], date: null }] })
  await renderPage(['/tidy'], TidyPage, '/tidy')
  expect(await screen.findByText(/Betrag 214,37/)).toBeTruthy()
  expect(screen.getByText(/^Datum: .* \/ unbekannt$/)).toBeTruthy()
  expect(screen.getByText('Eingegangen')).toBeTruthy()
  await user.click(screen.getByRole('radio', { name: '„Scan Nebenkosten“ steht vorne' }))
  await user.click(screen.getByRole('button', { name: 'Zusammenlegen' }))
  expect(await screen.findByText('Hier ist nichts zu tun')).toBeTruthy()
  const [behind, front] = pair.documents
  expect(await api.documents.get(behind.id)).toMatchObject({ status: 'part', duplicateOf: front.id })
  expect((await api.documents.get(front.id)).duplicates.map((d) => d.id)).toEqual([behind.id])
  await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  expect(await screen.findByRole('button', { name: 'Beide behalten' })).toBeTruthy()
  expect((await api.documents.get(behind.id)).status).toBe('filed')
})

it('keeps both and does not ask again', async () => {
  const user = userEvent.setup()
  stacks().open.length = 0
  duplicates().push(pair)
  await renderPage(['/tidy'], TidyPage, '/tidy')
  await user.click(await screen.findByRole('button', { name: 'Beide behalten' }))
  expect(await screen.findByText('Hier ist nichts zu tun')).toBeTruthy()
  expect(requests).toContain(`POST /api/v1/duplicates/${pair.id}/refuse`)
})
