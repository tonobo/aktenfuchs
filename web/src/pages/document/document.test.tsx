import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError, keys } from '@/api'
import { queryClient } from '@/app/session'
import { renderPage } from '@/pages/archive/test-router'
import { MoveConfirm } from '@/components/document/move-confirm'
import { ShareDialog } from '@/components/document/sharing'
import { Toaster } from '@/ui'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { DocumentPage } from '.'

beforeEach(() => void useMockServer())
afterEach(() => void vi.restoreAllMocks())

it('takes a document off the screen when it is no longer there', async () => {
  const doc = (await api.documents.list({ status: 'filed' })).items.find((d) => d.access.owner)!
  await renderPage(['/documents/$documentId'], DocumentPage, `/documents/${doc.id}`)
  await screen.findByRole('heading', { level: 1, name: doc.title })
  await api.documents.remove(doc.id)
  await api.documents.remove(doc.id, true)
  await queryClient.invalidateQueries({ queryKey: keys.document(doc.id) })
  await waitFor(() => expect(screen.queryByRole('heading', { level: 1, name: doc.title })).toBeNull())
})

const offline = () => Promise.reject(new ApiError(0, 'offline', ''))
async function openFiled() {
  const doc = (await api.documents.list({ status: 'filed' })).items.find((d) => d.access.owner && d.facts.length > 0)!
  await renderPage(['/documents/$documentId'], () => <><DocumentPage /><Toaster /></>, `/documents/${doc.id}`)
  await screen.findByRole('heading', { level: 1, name: doc.title })
  return doc
}

it('takes back an edit made without a connection, keeps the text and says so', async () => {
  const doc = await openFiled()
  const update = vi.spyOn(api.documents, 'update').mockImplementation(offline)
  const field = screen.getAllByLabelText<HTMLTextAreaElement>('Titel')[0]
  fireEvent.focus(field)
  fireEvent.change(field, { target: { value: 'Neuer Titel' } })
  fireEvent.blur(field)
  expect(await screen.findByText('Noch nicht gespeichert.')).toBeTruthy()
  expect(field.value).toBe('Neuer Titel')
  expect(screen.getByRole('heading', { level: 1, name: doc.title })).toBeTruthy()
  update.mockRestore()
  fireEvent.blur(field)
  expect(await screen.findByRole('heading', { level: 1, name: 'Neuer Titel' })).toBeTruthy()
  expect(screen.queryByText('Noch nicht gespeichert.')).toBeNull()
  await waitFor(async () => expect((await api.documents.get(doc.id)).title).toBe('Neuer Titel'))
})

it('keeps what another device has entered while the form was open, and asks where both changed the same', async () => {
  const doc = await openFiled()
  await api.documents.setFacts(doc.id, [{ key: 'gross', type: 'money', value: '12.00', currency: 'EUR' }])
  await queryClient.invalidateQueries({ queryKey: keys.document(doc.id) })
  const section = () => screen.getAllByRole('heading', { name: 'Erkannte Angaben' })[0].closest('section')!
  await waitFor(() => expect(section().textContent).toContain('12,00'))
  fireEvent.click(within(section()).getByRole('button', { name: 'Bearbeiten' }))
  const gross = () => within(section()).getByLabelText<HTMLInputElement>('Betrag')
  fireEvent.change(gross(), { target: { value: '14' } })
  // Meanwhile elsewhere: another amount, and one more value.
  await api.documents.setFacts(doc.id, [{ key: 'gross', type: 'money', value: '13.00', currency: 'EUR' }, { key: 'Kundennummer', type: 'text', value: 'K-1' }])
  fireEvent.click(within(section()).getByRole('button', { name: 'Speichern' }))
  expect(await within(section()).findByText(/^Inzwischen steht hier 13,00/)).toBeTruthy()
  expect(gross().value).toBe('14')
  expect((await api.documents.get(doc.id)).facts.map((f) => f.value).sort()).toEqual(['13.00', 'K-1'])
  fireEvent.click(within(section()).getByRole('button', { name: 'Speichern' }))
  await waitFor(async () => expect((await api.documents.get(doc.id)).facts.map((f) => f.value).sort()).toEqual(['14.00', 'K-1']))
})

it('does not overwrite a title that changed while somebody was typing', async () => {
  const doc = await openFiled()
  const field = screen.getAllByLabelText<HTMLTextAreaElement>('Titel')[0]
  fireEvent.focus(field)
  fireEvent.change(field, { target: { value: 'Meiner' } })
  await api.documents.update(doc.id, { title: 'Deiner' })
  await queryClient.invalidateQueries({ queryKey: keys.document(doc.id) })
  await screen.findByRole('heading', { level: 1, name: 'Deiner' })
  fireEvent.blur(field)
  await screen.findAllByText(/inzwischen jemand geändert/)
  expect(field.value).toBe('Meiner')
  expect((await api.documents.get(doc.id)).title).toBe('Deiner')
  fireEvent.click(screen.getAllByRole('button', { name: 'Noch einmal' })[0])
  await waitFor(async () => expect((await api.documents.get(doc.id)).title).toBe('Meiner'))
})

it('says which shares end before a document moves', async () => {
  const doc = await api.documents.get((await api.documents.list({ status: 'filed' })).items.find((d) => d.access.owner)!.id)
  const move = vi.fn()
  const shared = { ...doc, access: { ...doc.access, sharedVia: [{ shareId: 's', targetTenantId: 't', targetName: 'Eltern' }] } }
  await renderWithApp(<MoveConfirm doc={shared} target={{ id: 'x', name: 'Greta' }} onClose={() => undefined} onMove={move} />)
  const ask = await screen.findByRole('alertdialog', { name: 'Zu Greta verschieben?' })
  expect(ask.textContent).toContain('Die Freigaben für Eltern enden dabei.')
  expect(move).not.toHaveBeenCalled()
  fireEvent.click(within(ask).getAllByRole('button').at(-1)!)
  expect(move).toHaveBeenCalledWith({ id: 'x', name: 'Greta', withMail: false })
})

it('says before sharing a mail that everything in it goes along', async () => {
  const own = (await api.documents.list({})).items.filter((d) => d.access.owner)
  const note = /auch Bcc, und allen Anhängen/
  for (const mail of [true, false]) {
    const doc = await api.documents.get(own.find((d) => (d.mime === 'message/rfc822') === mail)!.id)
    const { unmount } = await renderWithApp(<ShareDialog doc={{ ...doc, shares: [], access: { ...doc.access, sharedVia: [] } }} open onOpenChange={() => undefined} />)
    fireEvent.click(await screen.findByRole('radio', { name: /Eltern/ }))
    await screen.findByRole('button', { name: /Eltern/ })
    expect(screen.queryAllByText(note)).toHaveLength(mail ? 1 : 0)
    unmount()
  }
})

it('says that a password is wrong, and offers both files after the right one', async () => {
  const locked = (await api.documents.list({ status: 'inbox' })).items.find((d) => d.processing?.error === 'pdf_encrypted')!
  await renderPage(['/documents/$documentId'], () => <><DocumentPage /><Toaster /></>, `/documents/${locked.id}`)
  const enter = async (password: string) => {
    fireEvent.change((await screen.findAllByLabelText('Passwort der Datei'))[0], { target: { value: password } })
    fireEvent.click(screen.getAllByRole('button', { name: 'Öffnen' })[0])
  }
  await enter('falsch')
  expect(await screen.findByText('Das Passwort passt nicht.')).toBeTruthy()
  await enter('lindenblatt')
  expect((await screen.findAllByText('Das Passwort passt')).length).toBeGreaterThan(0)
  const files = (await api.documents.get(locked.id)).files
  expect(files.find((f) => f.role === 'original')?.protection).toBe('password')
})

it('says with whom a suggested tag would share, and takes it on a tap only', async () => {
  const share = (await api.shares.list()).items.find((s) => s.subject === 'tag')!
  const tag = (await api.tags.list()).items.find((x) => x.id === share.subjectId)!
  const doc = (await api.documents.list({ status: 'filed' })).items.find((d) => d.access.owner && d.tenantId === tag.tenantId && !d.tags.some((x) => x.id === tag.id))!
  const full = await api.documents.get(doc.id)
  vi.spyOn(api.documents, 'get').mockImplementation((id) => Promise.resolve({ ...full, id, suggestedTags: [tag] }))
  const update = vi.spyOn(api.documents, 'update')
  await renderPage(['/documents/$documentId'], DocumentPage, `/documents/${doc.id}`)
  expect((await screen.findAllByText(new RegExp(`„${tag.name}“ teilt mit ${share.targetName}`))).length).toBeGreaterThan(0)
  expect(update).not.toHaveBeenCalled()
  fireEvent.click(screen.getAllByRole('button', { name: `Tag „${tag.name}“ übernehmen` })[0])
  await waitFor(() => expect(update).toHaveBeenCalledWith(doc.id, expect.objectContaining({ addTagIds: [tag.id] })))
})

it('does not say that linked documents are without AI when some are not', async () => {
  const [doc, other] = (await api.documents.list({ status: 'filed' })).items.filter((d) => d.access.owner && d.aiPolicy === 'standard')
  const full = await api.documents.get(doc.id)
  const get = api.documents.get
  vi.spyOn(api.documents, 'get').mockImplementation((id, signal) => (id === doc.id ? Promise.resolve({ ...full, aiPolicy: 'none', links: [{ id: 'l', kind: 'document', targetId: other.id, title: other.title }] }) : get(id, signal)))
  vi.spyOn(api.documents, 'bulk').mockResolvedValue({ ok: [], failed: [{ id: other.id, code: 'forbidden' }] })
  await renderPage(['/documents/$documentId'], () => <><DocumentPage /><Toaster /></>, `/documents/${doc.id}`)
  fireEvent.click((await screen.findAllByRole('button', { name: 'Auch ohne KI' }))[0])
  expect((await screen.findAllByText('1 Dokument konnte nicht geändert werden')).length).toBeGreaterThan(0)
  expect(screen.queryByText('Auch diese Dokumente sind jetzt ohne KI')).toBeNull()
})

it('offers to take linked documents from the AI as well', async () => {
  const [doc, other] = (await api.documents.list({ status: 'filed' })).items.filter((d) => d.access.owner && d.aiPolicy === 'standard')
  const full = await api.documents.get(doc.id)
  const get = api.documents.get
  vi.spyOn(api.documents, 'get').mockImplementation((id, signal) => (id === doc.id ? Promise.resolve({ ...full, aiPolicy: 'none', links: [{ id: 'l', kind: 'document', targetId: other.id, title: other.title }] }) : get(id, signal)))
  await renderPage(['/documents/$documentId'], DocumentPage, `/documents/${doc.id}`)
  fireEvent.click((await screen.findAllByRole('button', { name: 'Auch ohne KI' }))[0])
  await waitFor(async () => expect((await get(other.id)).aiPolicy).toBe('none'))
})

it('names who else gets to see a document before it is shared', async () => {
  const doc = await api.documents.get((await api.documents.list({ status: 'filed' })).items.find((d) => d.access.owner && d.tenantName === 'Mara Winterfeld')!.id)
  await renderWithApp(<ShareDialog doc={{ ...doc, shares: [], access: { ...doc.access, sharedVia: [] } }} open onOpenChange={() => undefined} />)
  fireEvent.click(await screen.findByRole('radio', { name: /Eltern/ }))
  expect(await screen.findByText('Jannis Winterfeld sieht dann dieses Dokument.')).toBeTruthy()
})

it('lets people say that an amount is no expense', async () => {
  const doc = await openFiled()
  const kind = await screen.findByLabelText<HTMLSelectElement>('Zählt als')
  expect(kind.value).toBe('cost')
  fireEvent.change(kind, { target: { value: 'financed' } })
  await waitFor(async () => expect((await api.documents.get(doc.id)).facts.find((f) => f.key === 'amount_kind')).toMatchObject({ value: 'financed', source: 'user' }))
  expect(screen.getByLabelText<HTMLSelectElement>('Zählt als').value).toBe('financed')
})
