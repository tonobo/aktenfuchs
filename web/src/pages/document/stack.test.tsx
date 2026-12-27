import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { DocumentPage } from '.'
import { MergeDialog } from './merge-dialog'

beforeEach(() => void useMockServer())

const page = () => <><DocumentPage /><Toaster /></>
const joined = async () => {
  const own = (await api.documents.list({ status: 'filed' })).items.filter((d) => d.access.owner)
  const parts = own.filter((d) => d.tenantId === own[0].tenantId).slice(0, 2)
  const { ids: [id] } = await api.documents.merge(parts.map((d) => d.id))
  return { id, parts }
}

it('shows what a document is made of, and takes it apart', async () => {
  const { id, parts } = await joined()
  await renderPage(['/documents/$documentId', '/inbox'], page, `/documents/${id}`)
  const section = within(await screen.findByRole('region', { name: 'Besteht aus' }))
  expect(section.getAllByRole('link').map((l) => l.getAttribute('href'))).toEqual(parts.map((p) => `/documents/${p.id}`))
  fireEvent.click(section.getByRole('button', { name: 'Wieder trennen' }))
  await waitFor(async () => expect((await api.documents.get(parts[0].id)).status).toBe('filed'))
  expect((await api.documents.get(id)).status).toBe('trashed')
})

it('leads from a part to the whole, and offers no changes', async () => {
  const { id, parts } = await joined()
  await renderPage(['/documents/$documentId'], page, `/documents/${parts[1].id}`)
  expect((await screen.findByRole('link', { name: 'Das Ganze öffnen' })).getAttribute('href')).toBe(`/documents/${id}`)
  expect(screen.queryByRole('button', { name: 'Teilen' })).toBeNull()
  expect(screen.queryByLabelText('Titel')).toBeNull()
})

it('lets people put the chosen documents in order first', async () => {
  const docs = (await api.documents.list({ status: 'filed' })).items.slice(0, 3)
  await renderPage(['/archive', '/documents/$documentId'], () => <MergeDialog docs={docs} open onOpenChange={() => {}} />, '/archive')
  const list = within((await screen.findByRole('dialog')).querySelector('ol')!)
  const rows = () => list.getAllByRole('listitem').map((l) => l.textContent)
  expect(rows()).toHaveLength(3)
  fireEvent.click(within(list.getAllByRole('listitem')[2]).getAllByRole('button')[0])
  expect(rows()[1]).toContain(docs[2].title)
  fireEvent.click(within(list.getAllByRole('listitem')[0]).getAllByRole('button')[2])
  expect(rows()).toHaveLength(2)
})

it('shows a duplicate behind its document, and separates it', async () => {
  const [{ id, documents: [main, copy] }] = (await api.duplicates.list()).open
  await api.duplicates.merge(id, main.id)
  await renderPage(['/documents/$documentId', '/inbox'], page, `/documents/${main.id}`)
  const section = within(await screen.findByRole('region', { name: 'Dasselbe noch einmal' }))
  expect(section.getByRole('link').getAttribute('href')).toBe(`/documents/${copy.id}`)
  fireEvent.click(section.getByRole('button', { name: `„${copy.title}“ wieder trennen` }))
  await waitFor(() => expect(screen.queryByRole('region', { name: 'Dasselbe noch einmal' })).toBeNull())
  expect((await api.documents.get(copy.id)).status).toBe('filed')
})

it('leads from a duplicate to the document in front', async () => {
  const [{ id, documents: [main, copy] }] = (await api.duplicates.list()).open
  await api.duplicates.merge(id, main.id)
  await renderPage(['/documents/$documentId', '/inbox'], page, `/documents/${copy.id}`)
  expect(await screen.findByText('Das ist ein Duplikat. Vorne steht ein anderes Dokument.')).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Das andere öffnen' }).getAttribute('href')).toBe(`/documents/${main.id}`)
  expect(screen.queryByText(/Das ist ein Teil von/)).toBeNull()
})
