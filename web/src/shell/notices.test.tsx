import { cleanup, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, keys, type BackupStatus } from '@/api'
import { queryClient } from '@/app/session'
import { testRouter } from '@/pages/deadlines/test-router'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { BackupBanner, RestoredBanner } from './notices'

beforeEach(() => {
  useMockServer()
})
afterEach(() => {
  vi.restoreAllMocks()
})

const show = async (path = '/inbox') => {
  await renderWithApp(testRouter(() => <><p>Seite</p><RestoredBanner /><BackupBanner /></>, path).element)
  await screen.findByText('Seite')
}
const notice = async (n: BackupStatus['notice']) => {
  const status = await api.admin.backup()
  return vi.spyOn(api.admin, 'backup').mockResolvedValue({ ...status, notice: n })
}

it('tells everybody once that the server went back in time', async () => {
  const me = await api.me.get()
  const get = vi.spyOn(api.me, 'get').mockResolvedValue({ ...me, restoredTo: '2026-05-04T10:00:00Z', restoredOff: ['calendar', 'webhooks'] })
  const seen = vi.spyOn(api.me, 'seenRestore')
  await show('/documents')
  const text = (await screen.findByRole('status')).textContent
  expect(text).toMatch(/Stand vom 4\. Mai 2026/)
  expect(text).toMatch(/gilt wieder: Freigaben, Mitglieder/)
  expect(text).toContain('Aus, bis du es wieder einschaltest: Kalender und Webhooks.')
  expect(text).not.toMatch(/Firefly|Mitteilungen/)
  expect(screen.getByRole('link', { name: 'Freigaben ansehen' })).toBeTruthy()
  get.mockResolvedValue(me)
  await userEvent.setup().click(screen.getByRole('button', { name: 'Erledigt' }))
  await waitFor(() => expect(screen.queryByRole('status')).toBeNull())
  expect(seen).toHaveBeenCalled()
})

it('tells an admin once, and first what the server waits for', async () => {
  await api.me.get().then((me) => vi.spyOn(api.me, 'get').mockResolvedValue({ ...me, restoredTo: '2026-05-04T10:00:00Z' }))
  await notice('restored')
  await show()
  const banners = await screen.findAllByRole('status')
  expect(banners).toHaveLength(1)
  expect(banners[0].textContent).toMatch(/Stand vom 4\. Mai 2026.*prüf, wer jetzt Zugriff hat/)
  expect(banners[0].textContent).not.toContain('Aus, bis')
  expect(screen.getByRole('link', { name: 'Ansehen' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Erledigt' })).toBeNull()
})

it('tells an admin on the start page that there is no backup, and cannot be clicked away', async () => {
  await notice('none')
  await show()
  expect((await screen.findByRole('status')).textContent).toContain('Es gibt keine Sicherung')
  expect(screen.getByRole('link', { name: 'Ansehen' })).toBeTruthy()
  expect(screen.queryByRole('button')).toBeNull()
})

it('asks nobody else, and nowhere else', async () => {
  const asked = await notice('none')
  await show('/documents')
  expect(screen.queryByRole('status')).toBeNull()
  cleanup()
  const me = await api.me.get()
  queryClient.setQueryData(keys.me(), { ...me, user: { ...me.user, isAdmin: false } })
  await show()
  expect(screen.queryByRole('status')).toBeNull()
  expect(asked).not.toHaveBeenCalled()
})

it('says nothing while all is well', async () => {
  const asked = await notice('')
  await show()
  await waitFor(() => expect(asked).toHaveBeenCalled())
  expect(screen.queryByRole('status')).toBeNull()
})
