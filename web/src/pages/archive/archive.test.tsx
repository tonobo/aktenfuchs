import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '@/api'
import { useMockServer } from '@/test/mock-server'
import { ArchivePage } from './index'
import { renderPage } from './test-router'
import { blockStarts } from './window'

let server: ReturnType<typeof useMockServer>
beforeEach(() => {
  // happy-dom has no layout: the phone layout and only the first block are drawn.
  server = useMockServer()
})
afterEach(() => void vi.restoreAllMocks())
const open = (url: string) => renderPage(['/archive'], ArchivePage, url)
const boxes = () => screen.findAllByRole('checkbox', {}, { timeout: 3000 })
const tagged = async (name: string) => (await api.documents.list({ limit: 200 })).items.filter((d) => d.tags.some((x) => x.name === name)).map((d) => d.id).sort()

describe('blocks', () => {
  it('starts with a group, joins small ones and cuts long ones after full rows', () => {
    const items = [...Array<string>(10).fill('a'), ...Array<string>(35).fill('b'), ...Array<string>(130).fill('c')]
    expect(blockStarts(items, (x) => x, 60)).toEqual([0, 45, 105, 165])
    expect(blockStarts(Array(125).fill(''), () => undefined, 60)).toEqual([0, 60, 120])
    expect(blockStarts([], () => undefined, 60)).toEqual([])
  })
})

it('asks for filed documents with the filters of the address', async () => {
  await open('/archive?category=c1&amountMin=50')
  await waitFor(() => expect(server.requests.some((r) => r.includes('/documents?') && r.includes('status=filed') && r.includes('category=c1') && r.includes('amountMin=50'))).toBe(true))
})

it('finds shared documents that their owner has not filed yet', async () => {
  await open('/archive?shared=with_me')
  await waitFor(() => expect(server.requests.some((r) => r.includes('shared=with_me'))).toBe(true))
  expect(server.requests.some((r) => r.includes('shared=with_me') && r.includes('status='))).toBe(false)
})

it('puts a new tag on the chosen documents, and undo leaves no trace of it', async () => {
  const user = userEvent.setup()
  await open('/archive')
  const [first, second] = await boxes()
  await user.click(first)
  await user.click(second)
  await user.click(within(screen.getByRole('toolbar')).getByRole('button', { name: 'Tag' }))
  await user.type(await screen.findByRole('combobox'), 'Urlaub{Enter}')
  await user.click(screen.getByRole('button', { name: 'Tag setzen' }))
  const undo = await screen.findByRole('button', { name: 'Rückgängig' })
  expect(await tagged('Urlaub')).toHaveLength(2)
  expect(screen.queryByRole('toolbar')).toBeNull()
  await user.click(undo)
  await waitFor(async () => expect((await api.tags.list()).items.some((x) => x.name === 'Urlaub')).toBe(false))
  expect(await tagged('Urlaub')).toHaveLength(0)
})

it('undo keeps a tag on documents that had it before', async () => {
  const user = userEvent.setup()
  const before = await tagged('Vertrag')
  await open('/archive')
  await user.click(await screen.findByRole('checkbox', { name: /Kfz-Versicherung/ }))
  await user.click(screen.getByRole('checkbox', { name: /Steuerbescheid/ }))
  await user.click(within(screen.getByRole('toolbar')).getByRole('button', { name: 'Tag' }))
  await user.click(await screen.findByRole('option', { name: /Vertrag/ }))
  await user.click(screen.getByRole('button', { name: 'Tag setzen' }))
  const undo = await screen.findByRole('button', { name: 'Rückgängig' })
  expect(await tagged('Vertrag')).toHaveLength(before.length + 1)
  await user.click(undo)
  await waitFor(async () => expect(await tagged('Vertrag')).toEqual(before))
})

it('shares only own documents and takes exactly these shares back', async () => {
  const user = userEvent.setup()
  const before = (await api.shares.list()).items.map((s) => s.id)
  await open('/archive')
  await user.click(await screen.findByRole('checkbox', { name: /Ferienhaus/ }))
  await user.click(screen.getByRole('checkbox', { name: /Steuerbescheid/ }))
  await user.click(within(screen.getByRole('toolbar')).getByRole('button', { name: 'Teilen' }))
  expect(await screen.findByText(/Gilt für 1 von 2/)).toBeTruthy()
  await user.click(await screen.findByRole('option', { name: /Eltern/ }))
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Teilen' }))
  const undo = await screen.findByRole('button', { name: 'Rückgängig' })
  expect((await api.shares.list()).items).toHaveLength(before.length + 1)
  await user.click(undo)
  await waitFor(async () => expect((await api.shares.list()).items.map((s) => s.id)).toEqual(before))
})

it('says when mails are among the documents to share', async () => {
  const user = userEvent.setup()
  await open('/archive?status=inbox')
  await user.click(await screen.findByRole('checkbox', { name: /Ihre neue Abrechnung ist da/ }))
  await user.click(within(screen.getByRole('toolbar')).getByRole('button', { name: 'Teilen' }))
  expect(await screen.findByText(/auch Bcc, und allen Anhängen/)).toBeTruthy()
})

it('brings the shares back when a move is undone', async () => {
  const user = userEvent.setup()
  const shares = async () => (await api.shares.list()).items.map((s) => [s.subjectId, s.targetTenantId, s.permission].join(' ')).sort()
  const before = await shares()
  await open('/archive')
  await user.click(await screen.findByRole('checkbox', { name: /Kfz-Versicherung/ }))
  await user.click(within(screen.getByRole('toolbar')).getByRole('button', { name: 'Verschieben' }))
  const dialog = await screen.findByRole('dialog')
  await user.click(within(dialog).getAllByRole('option')[0])
  await user.click(within(dialog).getByRole('button', { name: 'Verschieben' }))
  const undo = await screen.findByRole('button', { name: 'Rückgängig' })
  expect(await shares()).not.toEqual(before)
  await user.click(undo)
  await waitFor(async () => expect(await shares()).toEqual(before))
})

it('asks before a large selection is read again for money, but not for a few', async () => {
  const user = userEvent.setup()
  const own = (await api.documents.list({ status: 'filed', limit: 200 })).items.filter((d) => d.access.owner)
  await api.documents.update(own[0].id, { aiPolicy: 'none' })
  const reprocess = vi.spyOn(api.documents, 'bulk')
  await open('/archive')
  const again = async () => {
    await user.click(within(screen.getByRole('toolbar')).getByRole('button', { name: 'Mehr' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Neu auslesen' }))
  }
  await user.click((await boxes())[0])
  await user.click(screen.getByRole('button', { name: /^Alle.*auswählen/ }))
  await again()
  const ask = await screen.findByRole('alertdialog', { name: `${own.length} Dokumente neu auslesen?` })
  expect(ask.textContent).toMatch(/gehen noch einmal an die KI-Dienste.*bleib/)
  expect(reprocess).not.toHaveBeenCalled()
  await user.click(within(ask).getByRole('button', { name: 'Neu auslesen' }))
  await waitFor(() => expect(reprocess).toHaveBeenCalledTimes(1))

  await waitFor(() => expect(screen.queryByRole('toolbar')).toBeNull())
  await user.click(screen.getByRole('checkbox', { name: /Kfz-Versicherung/ }))
  await again()
  await waitFor(() => expect(reprocess).toHaveBeenCalledTimes(2))
  expect(screen.queryByRole('alertdialog')).toBeNull()
})
