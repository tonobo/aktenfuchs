import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { testRouter } from '../../deadlines/test-router'
import { SettingsPage } from '../index'

beforeEach(() => {
  useMockServer()
})
afterEach(() => {
  vi.restoreAllMocks()
})

const base = { keys: [], ready: true, expected: true, targets: [] }

async function open(path: string) {
  await renderWithApp(testRouter(() => <><SettingsPage /><Toaster /></>, path).element)
  return userEvent.setup()
}

it('says how to set up the backup that is missing', async () => {
  vi.spyOn(api.admin, 'backup').mockResolvedValue({ notice: 'none', ...base, restored: null })
  const user = await open('/settings/admin')
  expect(await screen.findByText('Es gibt keine Sicherung')).toBeTruthy()
  await user.click(screen.getByRole('link', { name: 'Einrichten' }))
  expect(await screen.findByText('Das brauchst du')).toBeTruthy()
})

it('shows who has access again after a restore, and only then goes on', async () => {
  const status = { notice: 'restored' as const, ...base, restored: { to: '2026-05-04T10:00:00Z', restoredAt: '2026-05-06T10:00:00Z', resumedAt: null } }
  const backup = vi.spyOn(api.admin, 'backup').mockResolvedValue(status)
  vi.spyOn(api.admin, 'backupReview').mockResolvedValue({
    to: status.restored.to,
    people: [{ name: 'Eva', email: 'eva@example.org', admin: true, blocked: false }],
    members: [{ archive: 'Werkstatt', name: 'Ben', role: 'viewer', pending: true }],
    shares: [{ from: 'Anna', to: 'Ben', documents: 1, groups: 2 }],
  })
  const seen = vi.spyOn(api.me, 'seenRestore')
  const resume = vi.spyOn(api.admin, 'resumeBackup').mockResolvedValue(undefined)
  const user = await open('/settings/admin/backup')
  expect(await screen.findByText(/wieder auf dem Stand vom 4\. Mai 2026/)).toBeTruthy()
  expect(within(screen.getByRole('list', { name: 'Wer sich anmelden kann' })).getByText('eva@example.org')).toBeTruthy()
  expect(screen.getByText('Werkstatt, darf lesen')).toBeTruthy()
  expect(screen.getByText('Anna teilt mit Ben')).toBeTruthy()
  expect(screen.getByText('1 Dokument, 2 Tags oder Eingangswege')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Liste geprüft, weiter geht es' }))
  backup.mockResolvedValue({ ...status, notice: 'none', restored: { ...status.restored, resumedAt: '2026-05-06T11:00:00Z' } })
  const dialog = await screen.findByRole('alertdialog').catch(() => screen.findByRole('dialog'))
  expect(resume).not.toHaveBeenCalled()
  await user.click(within(dialog).getByRole('button', { name: 'Liste geprüft, weiter geht es' }))
  await waitFor(() => expect(resume).toHaveBeenCalled())
  await waitFor(() => expect(seen).toHaveBeenCalled())
  expect(await screen.findByText('Es gibt keine Sicherung')).toBeTruthy()
})

it('switches on again what a restore has switched off', async () => {
  const [token] = (await api.apiTokens.list()).items
  const [hook] = (await api.webhooks.list()).items
  vi.spyOn(api.apiTokens, 'list').mockResolvedValue({ items: [{ ...token, off: true }], total: 1, nextCursor: null })
  vi.spyOn(api.webhooks, 'list').mockResolvedValue({ items: [{ ...hook, enabled: false }], total: 1, nextCursor: null })
  vi.spyOn(api.calendarToken, 'get').mockResolvedValue({ url: 'https://akten.example.org/calendar/x.ics', off: true })
  const enable = [vi.spyOn(api.apiTokens, 'enable'), vi.spyOn(api.webhooks, 'enable'), vi.spyOn(api.calendarToken, 'enable')]
  const user = await open('/settings/integrations')
  await waitFor(() => expect(screen.getByText('Für Fortgeschrittene: Zugang mit Schlüssel').closest('details')?.open).toBe(true))
  await user.click(await screen.findByRole('button', { name: `Zugang „${token.name}“ einschalten` }))
  await user.click(await screen.findByRole('button', { name: `Webhook ${hook.url} einschalten` }))
  expect(await screen.findByText(/Diese Adresse ist aus/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Einschalten' }))
  await waitFor(() => { for (const f of enable) expect(f).toHaveBeenCalledTimes(1) })
  await waitFor(() => expect(screen.queryByText(/Diese Adresse ist aus/)).toBeNull())
})
