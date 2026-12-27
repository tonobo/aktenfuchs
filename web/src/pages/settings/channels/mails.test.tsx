import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '@/api'
import { testRouter } from '@/pages/deadlines/test-router'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { SettingsPage } from '../index'

beforeEach(() => {
  useMockServer()
  sessionStorage.clear()
})
afterEach(() => vi.restoreAllMocks())

async function open() {
  const c = (await api.channels.list()).items.find((x) => x.kind === 'imap')!
  await api.channels.update(c.id, { config: { ...c.config, choose: true } })
  const { element } = testRouter(() => <><SettingsPage /><Toaster /></>, `/settings/channels/${c.id}?view=mails`)
  return { user: userEvent.setup(), show: () => renderWithApp(element) }
}

it('shows the senders as soon as the list has some', async () => {
  const { show } = await open()
  const base = { mine: true, unsure: 0, leave: 0, waiting: 0, taken: 0, failed: 0, since: null, open: 0, judging: false, sifting: false, unsifted: 0, noAi: false, waits: null, unsearched: 0, batches: [] }
  let made = false
  vi.spyOn(api.channelMails, 'choices').mockImplementation(() => Promise.resolve(made ? { ...base, total: 500, take: 50, senders: 1, listedTo: '2026-01-01T00:00:00Z', listed: true } : { ...base, total: 0, take: 0, senders: 0, listedTo: null, listed: false }))
  vi.spyOn(api.channelMails, 'senders').mockImplementation(() => Promise.resolve({ items: made ? [{ sender: 'stadtwerke', senderName: 'Stadtwerke', address: 'a@example.org', addresses: 3, rule: null, take: 50, unsure: 0, leave: 0, taken: 0, latest: '2026-01-01T00:00:00Z', subjects: ['x'] }] : [], total: 0, nextCursor: null }))
  await show()
  await screen.findByText('Keine Mail passt.')
  made = true
  expect(await screen.findByText('Stadtwerke', {}, { timeout: 8000 })).toBeTruthy()
  expect(screen.getByText('a@example.org und 2 weitere Adressen')).toBeTruthy()
  expect(screen.queryByText('Keine Mail passt.')).toBeNull()
}, 15_000)

it('takes what fits and takes it back', async () => {
  const { user, show } = await open()
  await show()
  await user.click(await screen.findByRole('button', { name: /6 Mails/ }))
  const dialog = await screen.findByRole('alertdialog').catch(() => screen.findByRole('dialog'))
  const buttons = within(dialog).getAllByRole('button')
  await user.click(buttons[buttons.length - 1])
  await user.click(await screen.findByRole('button', { name: /^Übernommen/ }))
  await user.click(await screen.findByRole('button', { name: /6 Mails vom/ }))
  const undo = await screen.findByRole('alertdialog').catch(() => screen.findByRole('dialog'))
  expect(undo.textContent).toContain('auch bei allen, mit denen du sie teilst')
  await user.click(within(undo).getByRole('button', { name: 'Rückgängig' }))
  await waitFor(() => expect(screen.getByRole('button', { name: /^Passt \D*6/ })).toBeTruthy())
})

it('offers to look among what is left out once the AI may look at all', async () => {
  const { user, show } = await open()
  const judge = vi.spyOn(api.channelMails, 'judge')
  await show()
  const ask = await screen.findByRole('button', { name: 'KI fragen' })
  expect(screen.queryByRole('button', { name: 'Auch dort suchen' })).toBeNull()
  await user.click(ask)
  await user.click(await screen.findByRole('button', { name: 'Auch dort suchen' }))
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Auch dort suchen' })).toBeNull())
  expect(judge).toHaveBeenLastCalledWith(expect.any(String), true, true)
})

it('says why the look at senders rests', async () => {
  const { show } = await open()
  vi.spyOn(api.channelMails, 'choices').mockResolvedValue({ mine: true, total: 500, take: 50, senders: 1, unsure: 0, leave: 450, waiting: 0, taken: 0, failed: 0, since: null, listedTo: '2026-01-01T00:00:00Z', listed: true, open: 0, judging: true, sifting: true, unsifted: 90, noAi: false, waits: 'ai_cap', unsearched: 0, batches: [] })
  await show()
  const title = await screen.findByText('Die KI prüft noch 90 Absender unter „Passt nicht“.')
  expect(title.parentElement!.textContent.length).toBeGreaterThan(title.textContent.length)
})

it('opens a mail before one decides about it', async () => {
  const { user, show } = await open()
  const decide = vi.spyOn(api.channelMails, 'decide')
  await show()
  await user.click(await screen.findByRole('button', { name: 'Mails von Stadtwerke Falkenbrück zeigen' }))
  await user.click(await screen.findByRole('button', { name: 'Ihre Rechnung für November' }))
  const dialog = await screen.findByRole('dialog')
  await within(dialog).findByText(/anbei finden Sie die Unterlagen/)
  expect(within(dialog).getByRole('button', { name: 'Rechnung.pdf' })).toBeTruthy()
  await user.click(within(dialog).getByRole('button', { name: /weglassen/i }))
  await waitFor(() => expect(decide).toHaveBeenCalledWith(expect.any(String), [expect.any(String)], 'leave'))
})

it('takes only the latest mails first', async () => {
  const { user, show } = await open()
  const now = await api.channelMails.choices((await api.channels.list()).items.find((x) => x.kind === 'imap')!.id)
  vi.spyOn(api.channelMails, 'choices').mockResolvedValue({ ...now, take: 2000 })
  const take = vi.spyOn(api.channelMails, 'take')
  await show()
  await user.click(await screen.findByRole('button', { name: 'Erst die neuesten 50' }))
  const dialog = await screen.findByRole('alertdialog').catch(() => screen.findByRole('dialog'))
  expect(dialog.textContent).toContain('Erst die neuesten 50 Mails')
  await user.click(within(dialog).getByRole('button', { name: 'Übernehmen' }))
  await waitFor(() => expect(take).toHaveBeenCalledWith(expect.any(String), 50))
})
