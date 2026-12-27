import { QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { api, type DocumentDetail } from '@/api'
import { queryClient } from '@/app/session'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { MoveConfirm } from './move-confirm'
import { newReaders } from './move-notes'

beforeEach(() => void useMockServer())

const mailed = async () => (await api.documents.list({})).items.find((d) => d.access.owner && d.source.subject && d.tenantName === 'Mara Winterfeld')!
async function ask(doc: DocumentDetail, name: string) {
  const target = (await api.tenants.list()).items.find((x) => x.name === name)!
  const onMove = vi.fn()
  await renderWithApp(<MoveConfirm doc={doc} target={target} onClose={() => undefined} onMove={onMove} />)
  return { dialog: await screen.findByRole('alertdialog'), onMove }
}
const box = 'Die E-Mail dazu mitgeben'

it('leaves the mail behind unless the person ticks it, and says who would read it', async () => {
  const { dialog, onMove } = await ask(await api.documents.get((await mailed()).id), 'Lotte Winterfeld')
  const tick = await within(dialog).findByRole('checkbox', { name: new RegExp(box) })
  expect(dialog.textContent).toContain('liest dann auch Lotte Winterfeld')
  expect(tick.getAttribute('aria-checked') ?? String((tick as HTMLInputElement).checked)).toBe('false')
  fireEvent.click(within(dialog).getByRole('button', { name: 'Verschieben' }))
  expect(onMove).toHaveBeenLastCalledWith(expect.objectContaining({ withMail: false }))
})

it('passes the mail on when it is ticked', async () => {
  const { dialog, onMove } = await ask(await api.documents.get((await mailed()).id), 'Lotte Winterfeld')
  fireEvent.click(await within(dialog).findByRole('checkbox', { name: new RegExp(box) }))
  fireEvent.click(within(dialog).getByRole('button', { name: 'Verschieben' }))
  await waitFor(() => expect(onMove).toHaveBeenLastCalledWith(expect.objectContaining({ withMail: true })))
})

it('forgets the tick with the question and with the target', async () => {
  const doc = await api.documents.get((await mailed()).id)
  const lotte = (await api.tenants.list()).items.find((x) => x.name === 'Lotte Winterfeld')!
  const props = { doc, onClose: () => undefined, onMove: () => undefined }
  const { rerender } = await renderWithApp(<MoveConfirm {...props} target={lotte} />)
  const show = (target: { id: string; name: string } | null) => rerender(<QueryClientProvider client={queryClient}><MoveConfirm {...props} target={target} /></QueryClientProvider>)
  const tick = () => screen.findByRole('checkbox', { name: new RegExp(box) })
  fireEvent.click(await tick())
  await waitFor(async () => expect((await tick()).getAttribute('aria-checked')).toBe('true'))
  fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
  show(null)
  show(lotte)
  expect((await tick()).getAttribute('aria-checked')).toBe('false')
  fireEvent.click(await tick())
  show({ id: 'somebody else', name: 'Greta Sommer' })
  expect((await tick()).getAttribute('aria-checked')).toBe('false')
})

it('does not ask where the same people read as before', async () => {
  const { dialog } = await ask(await api.documents.get((await mailed()).id), 'Keramikwerkstatt Winterfeld')
  await waitFor(() => expect(within(dialog).queryByRole('checkbox')).toBeNull())
})

it('says that a whole mail goes along', async () => {
  const doc = { ...(await api.documents.get((await mailed()).id)), mime: 'message/rfc822' }
  const { dialog } = await ask(doc, 'Lotte Winterfeld')
  expect(await within(dialog).findByText(/mit allen Kopfzeilen und Anhängen/)).toBeTruthy()
  expect(within(dialog).queryByRole('checkbox')).toBeNull()
})

it('knows who is new', async () => {
  const { items } = await api.tenants.list()
  const id = (name: string) => items.find((x) => x.name === name)!.id
  expect(newReaders(id('Mara Winterfeld'), id('Lotte Winterfeld'), items)).toBe(true)
  expect(newReaders(id('Lotte Winterfeld'), id('Mara Winterfeld'), items)).toBe(false)
  expect(newReaders(id('Mara Winterfeld'), 'somebody else', items)).toBe(true)
})
