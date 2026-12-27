import { cleanup, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError } from '@/api'
import { queryClient } from '@/app/session'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { testRouter } from '../deadlines/test-router'
import { Toaster } from '@/ui'
import { SettingsPage } from './index'

beforeEach(() => {
  useMockServer()
})
afterEach(() => {
  vi.restoreAllMocks()
})

async function open(path: string) {
  const { router, element } = testRouter(() => <><SettingsPage /><Toaster /></>, path)
  await renderWithApp(element)
  return { router, user: userEvent.setup() }
}

it('lists every area and counts what needs attention', async () => {
  await open('/settings')
  expect(await screen.findByRole('link', { name: /Personen und Gruppen/ })).toBeTruthy()
  expect(screen.getByRole('link', { name: /Verwaltung/ })).toBeTruthy()
  expect(await screen.findByRole('link', { name: /Probleme.*2 Probleme/ })).toBeTruthy()
})

it('says who can see what', async () => {
  await open('/settings/people')
  expect(await screen.findByText(/Eltern sieht .*„Nebenkosten“/)).toBeTruthy()
  expect(screen.getByText('Alles sehen: du und Jannis Winterfeld.')).toBeTruthy()
})

it('stops sharing at once and can undo it', async () => {
  const { user } = await open('/settings/sharing')
  const before = (await api.shares.list()).items.length
  await user.click((await screen.findAllByRole('button', { name: /^Freigabe beenden/ }))[0])
  await waitFor(async () => expect((await api.shares.list()).items).toHaveLength(before - 1))
  await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  await waitFor(async () => expect((await api.shares.list()).items).toHaveLength(before))
})

it('lets somebody get rid of what others share', async () => {
  const { user } = await open('/settings/sharing')
  await user.click(await screen.findByRole('tab', { name: /Mit mir/ }))
  const [theirs] = (await api.documents.list({ shared: 'with_me' })).items
  await user.click((await screen.findAllByRole('button', { name: `Nicht mehr anzeigen: ${theirs.title}` }))[0])
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog.textContent).toContain('Das gilt für alle in „Eltern“.')
  await user.click(within(dialog).getByRole('button', { name: 'Nicht mehr anzeigen' }))
  await waitFor(async () => expect((await api.documents.list({ shared: 'with_me' })).items.map((d) => d.id)).not.toContain(theirs.id))
  expect(screen.queryByRole('button', { name: `Nicht mehr anzeigen: ${theirs.title}` })).toBeNull()
})

it('sets up a printer and leads on to the values for the device', async () => {
  const { user, router } = await open('/settings/channels/new')
  await user.click(await screen.findByRole('button', { name: /Drucker, der Scans verschickt/ }))
  await user.click(await screen.findByRole('button', { name: 'Einrichten' }))
  expect(await screen.findByText('Das wird gebraucht.')).toBeTruthy()
  await user.type(screen.getByRole('textbox', { name: 'Adresse für die Scans' }), 'Flur@akten.example.org')
  await user.type(screen.getByLabelText('Passwort zum Senden (freiwillig)'), 'geheim')
  expect(screen.getByText(/mindestens 12 Zeichen/, { selector: '[id$=error], [role=alert]' })).toBeTruthy()
  await user.clear(screen.getByLabelText('Passwort zum Senden (freiwillig)'))
  await user.click(screen.getByRole('button', { name: 'Einrichten' }))
  // The completed address, and the password this one time.
  const dialog = await screen.findByRole('dialog', { name: 'Zugang für „Drucker“' })
  const address = /flur-[a-z2-9]{6}@akten\.example\.org/.exec(dialog.textContent)?.[0] ?? ''
  expect(address).toBeTruthy()
  expect(within(dialog).getByText(/^[a-z2-9]{16}$/)).toBeTruthy()
  await user.click(within(dialog).getByRole('button', { name: 'Ich habe es kopiert' }))
  const recipient = (await screen.findByText('Empfänger')).parentElement
  expect(recipient?.textContent).toContain(address)
  expect(screen.getByText('post.example.org')).toBeTruthy()
  const id = router.state.location.pathname.split('/').pop()
  expect((await api.channels.list()).items.find((c) => c.id === id)).toMatchObject({ kind: 'smtp', name: 'Drucker', config: { address, hasPassword: true } })
})

it('leaves folders and our own network to administrators', async () => {
  const { user } = await open('/settings/channels/new')
  await user.click(await screen.findByRole('button', { name: /Scanner im Netz/ }))
  expect(screen.getByRole('switch', { name: /^Steht im eigenen Netz/ })).toBeTruthy()
  cleanup()
  const me = await api.me.get()
  queryClient.clear()
  vi.spyOn(api.me, 'get').mockResolvedValue({ ...me, user: { ...me.user, isAdmin: false } })
  const other = await open('/settings/channels/new')
  await other.user.click(await screen.findByRole('button', { name: /Scanner im Netz/ }))
  expect(screen.getByText(/frag die Person, die aktenfuchs verwaltet/)).toBeTruthy()
  expect(screen.queryByRole('switch', { name: /^Steht im eigenen Netz/ })).toBeNull()
  await other.user.click(screen.getByRole('button', { name: 'Anderer Weg' }))
  expect(await screen.findByRole('button', { name: /Scanner im Netz/ })).toBeTruthy()
  expect(screen.queryByRole('button', { name: /Ordner überwachen/ })).toBeNull()
})

it('says why the scanner does not start', async () => {
  const scanner = (await api.channels.list()).items.find((c) => c.kind === 'escl')
  vi.spyOn(api.channels, 'scan').mockRejectedValueOnce(new ApiError(409, 'conflict', 'There is no paper in the feeder.'))
  const { user } = await open(`/settings/channels/${scanner?.id}`)
  await user.click(await screen.findByRole('button', { name: 'Jetzt scannen' }))
  const dialog = await screen.findByRole('dialog')
  await user.click(within(dialog).getAllByRole('button', { name: /scannen|starten/i }).at(-1)!)
  expect(await within(dialog).findByText(/no paper in the feeder/)).toBeTruthy()
})

it('shows a new key exactly once', async () => {
  const { user } = await open('/settings/integrations')
  await user.click(await screen.findByText('Für Fortgeschrittene: Zugang mit Schlüssel'))
  await user.click(await screen.findByRole('button', { name: 'Neuer Zugang' }))
  await user.type(await screen.findByRole('textbox', { name: 'Wofür?' }), 'Laptop')
  await user.click(screen.getByRole('button', { name: 'Anlegen' }))
  const dialog = await screen.findByRole('dialog', { name: 'Zugang für „Laptop“' })
  expect(within(dialog).getByText(/nie wieder angezeigt/)).toBeTruthy()
  await user.click(within(dialog).getByRole('button', { name: 'Ich habe es kopiert' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(await screen.findByText('Laptop')).toBeTruthy()
})

it('asks before it merges tags', async () => {
  const { user } = await open('/settings/vocabulary')
  await user.click(await screen.findByRole('button', { name: /^Auto/ }))
  await user.click(await screen.findByRole('combobox', { name: 'Doppeltes Tag zusammenführen' }))
  await user.click(await screen.findByRole('option', { name: 'Vertrag' }))
  await user.click(screen.getByRole('button', { name: 'Zusammenführen' }))
  const ask = await screen.findByRole('alertdialog', { name: '„Auto“ in „Vertrag“ aufgehen lassen?' })
  expect((await api.tags.list()).items.some((x) => x.name === 'Auto')).toBe(true)
  await user.click(within(ask).getByRole('button', { name: 'Zusammenführen' }))
  await waitFor(async () => expect((await api.tags.list()).items.some((x) => x.name === 'Auto')).toBe(false))
})

it('decides about transactions that were not clear', async () => {
  const { user } = await open('/settings/integrations')
  const list = await screen.findByRole('list', { name: 'Offene Vorschläge' })
  expect(within(list).getAllByRole('listitem')).toHaveLength(3)
  await user.click(within(list).getByRole('button', { name: '„Lastschrift Stadtwerke“ passt nicht' }))
  await waitFor(() => expect(within(list).getAllByRole('listitem')).toHaveLength(2))
  const { documentId } = (await api.firefly.suggestions()).items[0]
  await user.click(within(list).getAllByRole('button', { name: 'Verknüpfen' })[0])
  await waitFor(() => expect(within(list).getAllByRole('listitem')).toHaveLength(1))
  await waitFor(async () => expect((await api.documents.get(documentId)).links.some((l) => l.kind === 'firefly')).toBe(true))
})

it('explains why an address is refused', async () => {
  const { user } = await open('/settings/integrations')
  await user.click(await screen.findByRole('button', { name: 'Neuer Webhook' }))
  const dialog = await screen.findByRole('dialog')
  const url = within(dialog).getByLabelText('Adresse')
  await user.type(url, 'http://hooks.example.org')
  await user.click(within(dialog).getByRole('button', { name: 'Anlegen' }))
  expect(await within(dialog).findByText(/muss mit https:\/\/ beginnen/)).toBeTruthy()
  await user.clear(url)
  expect(within(dialog).queryByText(/beginnen, damit/)).toBeNull()
  await user.type(url, 'https://192.168.1.4/x')
  await user.click(within(dialog).getByRole('button', { name: 'Anlegen' }))
  expect(await within(dialog).findByText(/liegt im Heimnetz/)).toBeTruthy()
})

it('asks for the token again when Firefly moves to another server', async () => {
  const { user } = await open('/settings/integrations')
  const url = await screen.findByDisplayValue('https://firefly.example.org')
  await user.clear(url)
  await user.type(url, 'https://money.example.org')
  await user.click(screen.getByRole('button', { name: 'Speichern' }))
  expect(await screen.findByText('Für diese Adresse ist noch kein Token gespeichert. Trag es ein.')).toBeTruthy()
})

it('says who set an integration up, and what to do when it stopped with their rights', async () => {
  const [hook] = (await api.webhooks.list()).items
  vi.spyOn(api.webhooks, 'list').mockResolvedValue({ items: [hook, { ...hook, id: 'x', enabled: false, createdBy: { id: 'j', name: 'Jannis' } }], total: 2, nextCursor: null })
  vi.spyOn(api.firefly, 'get').mockResolvedValue({ enabled: false, baseUrl: 'https://firefly.example.org', hasToken: false, createdBy: { id: 'j', name: '' } })
  await open('/settings/integrations')
  expect(await screen.findByText(`Eingerichtet von ${hook.createdBy!.name}`)).toBeTruthy()
  expect(screen.getByText(/^Ausgeschaltet\. Das passiert, wenn die Person/)).toBeTruthy()
  expect(await screen.findByText(/weil die Person, die sie eingerichtet hat/)).toBeTruthy()
})

it('exports ZIP files that a phone can open, unless told otherwise', async () => {
  const create = vi.spyOn(api.exports, 'create')
  const { user } = await open('/settings/export')
  expect(await screen.findByRole<HTMLInputElement>('radio', { name: /Als ZIP/ })).toHaveProperty('checked', true)
  await user.click(screen.getByRole('button', { name: 'Export starten' }))
  expect(create).toHaveBeenLastCalledWith(expect.objectContaining({ format: 'zip', volumeSize: 500_000_000, byYear: false }))
  expect(await screen.findByRole('link', { name: /^Teil 2: \d{4}–\d{4} \(/ })).toBeTruthy()

  await user.selectOptions(screen.getByRole('combobox', { name: /Wie groß/ }), 'Egal, ein einziges')
  await user.click(screen.getByRole('switch', { name: /Für jedes Jahr/ }))
  await user.click(screen.getByRole('button', { name: 'Export starten' }))
  expect(create).toHaveBeenLastCalledWith(expect.objectContaining({ format: 'zip', volumeSize: undefined, byYear: true }))

  await user.click(screen.getByRole('radio', { name: /Als TAR/ }))
  expect(screen.queryByRole('combobox', { name: /Wie groß/ })).toBeNull()
})

it('shows connected apps, how to add one, and lets one go', async () => {
  const { user } = await open('/settings/integrations')
  expect(await screen.findByRole('link', { name: 'claude.ai/customize/connectors' })).toBeTruthy()
  await user.click(screen.getByRole('radio', { name: 'Claude Code' }))
  expect(screen.getByText(/^claude mcp add --transport http aktenfuchs http/)).toBeTruthy()
  await user.click(await screen.findByRole('button', { name: '„Claude“ trennen' }))
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Trennen' }))
  await waitFor(async () => expect((await api.connectedApps.list()).items.map((x) => x.name)).toEqual(['Claude Code']))
})

it('lets somebody in with one tap, with AI or without', async () => {
  const change = vi.spyOn(api.admin, 'updateUser')
  const { user } = await open('/settings/admin')
  const list = await screen.findByRole('list', { name: 'Warten auf Freischaltung' })
  // Who waits longest comes first.
  expect(within(list).getAllByRole('listitem')[0].textContent).toContain('Bruno Falk')
  expect(screen.queryByRole('button', { name: /^Bruno Falk.*@/ })).toBeNull()
  await user.click(within(list).getAllByRole('switch', { name: /^KI auf Kosten dieses Servers/ })[0])
  await user.click(within(list).getByRole('button', { name: 'Bruno Falk freischalten' }))
  expect(change).toHaveBeenLastCalledWith(expect.any(String), { disabled: false, aiAllowed: true })
  expect(await screen.findByRole('button', { name: /^Bruno Falk.*@/ })).toBeTruthy()

  await user.click(await screen.findByRole('button', { name: 'Tilda Brandt ablehnen' }))
  await waitFor(() => expect(screen.queryByRole('list', { name: 'Warten auf Freischaltung' })).toBeNull())
  await user.click(await screen.findByRole('button', { name: 'Rückgängig' }))
  expect(await screen.findByRole('button', { name: 'Tilda Brandt freischalten' })).toBeTruthy()
})

it('marks whose last login is too long ago', async () => {
  const { items } = await api.admin.users()
  const until = (name: string) => (name.startsWith('Jannis') ? '2020-01-01T00:00:00Z' : '2999-01-01T00:00:00Z')
  vi.spyOn(api.admin, 'users').mockResolvedValue({ items: items.map((u) => ({ ...u, signInBy: until(u.name) })), total: items.length, nextCursor: null })
  await open('/settings/admin')
  expect((await screen.findAllByText('Muss sich neu anmelden')).length).toBe(1)
  expect(screen.getAllByRole('button', { name: /^Jannis Winterfeld/ })[0].textContent).toContain('Muss sich neu anmelden')
})

it('leaves the decision to the groups of the sign-on service', async () => {
  vi.spyOn(api.admin, 'access').mockResolvedValue({ newAccounts: 'wait', approvedGroup: 'akten', aiGroup: 'akten-ki' })
  const { items } = await api.admin.users()
  vi.spyOn(api.admin, 'users').mockResolvedValue({ items: items.map((u) => ({ ...u, byGroup: !u.isAdmin })), total: items.length, nextCursor: null })
  const { user } = await open('/settings/admin')
  expect(await screen.findByText(/wer dort in der Gruppe „akten“ ist/)).toBeTruthy()
  expect(screen.queryByRole('radio', { name: /Dürfen sofort/ })).toBeNull()
  expect(screen.queryByRole('button', { name: /freischalten$/ })).toBeNull()
  expect(screen.getByRole('button', { name: 'Tilda Brandt ablehnen' })).toBeTruthy()
  await user.click(screen.getAllByRole('button', { name: /^Jannis Winterfeld/ })[0])
  expect((await screen.findByRole('switch', { name: /^KI auf Kosten dieses Servers/ })).hasAttribute('disabled')).toBe(true)
})

it('names who would see more before two tags become one', async () => {
  const tags = (await api.tags.list()).items
  const shared = (await api.shares.list()).items.find((s) => s.subject === 'tag')!
  const docs = (await api.documents.list({ status: 'filed' })).items.filter((d) => d.access.owner)
  const other = tags.find((x) => x.tenantId === shared.ownerTenantId && x.id !== shared.subjectId && docs.some((d) => d.tags.some((y) => y.id === x.id) && !d.tags.some((y) => y.id === shared.subjectId)))!
  await expect(api.tags.merge(other.id, shared.subjectId)).rejects.toMatchObject({ code: 'would_share', fields: { with: expect.stringContaining(shared.targetName) as string } })
  const merge = vi.spyOn(api.tags, 'merge')
  const { user } = await open('/settings/vocabulary')
  await user.click(await screen.findByRole('button', { name: new RegExp(`^${other.name}`) }))
  await user.click(await screen.findByRole('combobox', { name: /Zusammenführen|Doppelt/ }))
  await user.click(await screen.findByRole('option', { name: new RegExp(tags.find((x) => x.id === shared.subjectId)!.name) }))
  await user.click(await screen.findByRole('button', { name: 'Zusammenführen' }))
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Zusammenführen' }))
  const more = await screen.findByRole('button', { name: 'Zusammenführen und teilen' })
  expect(screen.getByRole('alertdialog').textContent).toContain(shared.targetName)
  expect((await api.tags.list()).items.some((x) => x.id === other.id)).toBe(true)
  await user.click(more)
  await waitFor(async () => expect((await api.tags.list()).items.some((x) => x.id === other.id)).toBe(false))
  expect(merge.mock.calls.map((c) => c[2])).toEqual([false, true])
})

it('tells a person with a login who else is in the own archive', async () => {
  const mine = await api.tenants.get((await api.me.get()).user.personalTenantId)
  await open(`/settings/people/${mine.id}`)
  expect(await screen.findByText(/^Nur du/)).toBeTruthy()
  cleanup()
  const get = vi.spyOn(api.tenants, 'get').mockResolvedValue({ ...mine, members: [...(mine.members ?? []), { userId: 'x', name: 'Greta Beispiel', email: 'greta@example.org', role: 'admin', pending: false }] })
  queryClient.clear()
  await open(`/settings/people/${mine.id}`)
  expect(await screen.findByText(/^Alle Dokumente hier sehen du und Greta Beispiel/)).toBeTruthy()
  expect(screen.queryByText(/^Nur du/)).toBeNull()
  expect(get).toHaveBeenCalled()
})

it('offers to take the documents that are there from the AI as well', async () => {
  const mine = await api.tenants.update((await api.me.get()).user.personalTenantId, { aiPolicyDefault: 'none' })
  const update = vi.spyOn(api.tenants, 'update')
  const { user } = await open(`/settings/people/${mine.id}`)
  const text = await screen.findByText(/darf die KI noch lesen/)
  const all = await api.documents.list({ tenant: mine.id, limit: 1 })
  const closed = await api.documents.list({ tenant: mine.id, ai: 'none', limit: 1 })
  expect(text.textContent).toContain(String(all.total - closed.total))
  await user.click(screen.getByRole('button', { name: 'Auch ohne KI' }))
  await waitFor(() => expect(update).toHaveBeenLastCalledWith(mine.id, { aiPolicyDefault: 'none', aiExisting: true }))
})
