import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError } from '@/api'
import { leaveTo } from '@/lib/leave'
import { testRouter } from '@/pages/deadlines/test-router'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { SettingsPage } from '../index'

vi.mock('@/lib/leave', () => ({ leaveTo: vi.fn() }))
beforeEach(() => {
  useMockServer()
  sessionStorage.clear()
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.mocked(leaveTo).mockReset()
})

async function open(path: string) {
  const { router, element } = testRouter(() => <><SettingsPage /><Toaster /></>, path)
  await renderWithApp(element)
  return { router, user: userEvent.setup() }
}
const address = () => screen.getByRole('textbox', { name: 'Deine Mailadresse' })
const mailbox = async () => (await api.channels.list()).items.find((c) => c.kind === 'imap')!

it('goes from the address to the folder without asking for a server', async () => {
  const login = vi.spyOn(api.mailboxes, 'login')
  const { user, router } = await open('/settings/channels/new')
  await user.click(await screen.findByRole('button', { name: /Postfach abholen/ }))
  await user.type(await screen.findByRole('textbox', { name: 'Deine Mailadresse' }), 'mara@gmx.de')
  await user.click(screen.getByRole('button', { name: 'Weiter' }))
  expect(await screen.findByRole('heading', { name: 'GMX verbinden' })).toBeTruthy()
  expect(screen.getByText(/Schalte zuerst IMAP ein/)).toBeTruthy()
  expect(screen.queryByText('Mailserver')).toBeNull()
  await user.type(screen.getByLabelText('App-Passwort'), 'falsch')
  await user.click(screen.getByRole('button', { name: 'Anmelden' }))
  expect(await screen.findByText(/Ist IMAP bei GMX eingeschaltet/)).toBeTruthy()
  await user.clear(screen.getByLabelText('App-Passwort'))
  await user.type(screen.getByLabelText('App-Passwort'), 'richtig')
  await user.click(screen.getByRole('button', { name: 'Anmelden' }))
  expect(await screen.findByText('Verbunden mit mara@gmx.de')).toBeTruthy()
  expect(login).toHaveBeenLastCalledWith({ provider: 'gmx', kind: 'imap', config: { username: 'mara@gmx.de', password: 'richtig' } })

  // The folder made for this is suggested, and what comes first is shown before saving.
  expect((await screen.findByRole('radio', { name: /Belege/ })).getAttribute('checked')).not.toBeNull()
  expect(await screen.findByText('Zuerst kommen 13 Mails der letzten 30 Tage.')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Ordner „aktenfuchs“ anlegen' }))
  expect(await screen.findByText('Zuerst kommen 0 Mails der letzten 30 Tage.')).toBeTruthy()
  await user.click(screen.getByRole('radio', { name: '7 Tage' }))
  await user.click(screen.getByRole('button', { name: 'Einrichten' }))
  await waitFor(() => expect(router.state.location.pathname).not.toBe('/settings/channels/new'))
  const id = router.state.location.pathname.split('/').pop()
  expect((await api.channels.list()).items.find((c) => c.id === id)).toMatchObject({ kind: 'imap', name: 'GMX', config: { host: 'imap.gmx.net', folder: 'aktenfuchs', sinceDays: 7 } })
})

it('sends people to Google and says so when it did not work', async () => {
  const { user } = await open('/settings/channels/new?way=mailbox')
  await user.click(await screen.findByRole('button', { name: /Gmail/ }))
  await user.click(await screen.findByRole('button', { name: 'Weiter zu Google' }))
  expect(await screen.findByText('Das ist keine vollständige Mailadresse.')).toBeTruthy()
  expect(leaveTo).not.toHaveBeenCalled()
  await user.type(address(), 'mara@example.org')
  await user.click(screen.getByRole('button', { name: 'Weiter zu Google' }))
  await waitFor(() => expect(leaveTo).toHaveBeenCalledWith(expect.stringContaining('login=')))
})

it('explains a failed sign-in and still knows the address', async () => {
  sessionStorage.setItem('af-mailbox-address', 'mara@example.org')
  await open('/settings/channels/new?auth=google&signin=scope')
  expect(await screen.findByText(/Das Häkchen für den Zugriff/)).toBeTruthy()
  expect((await screen.findByRole<HTMLInputElement>('textbox', { name: 'Deine Mailadresse' })).value).toBe('mara@example.org')
})

it('is honest about Outlook without a registration, and offers another way', async () => {
  const { user } = await open('/settings/channels/new?way=mailbox&provider=outlook')
  expect(await screen.findByText('Outlook ist hier noch nicht eingerichtet')).toBeTruthy()
  expect(screen.queryByLabelText('Passwort')).toBeNull()
  expect(screen.getByRole('link', { name: /Anleitung für die Verwaltung/ }).getAttribute('href')).toBe('/api/v1/mailboxes/guide')
  await user.click(screen.getByRole('button', { name: 'Eigene Mailadresse' }))
  expect(await screen.findByRole('textbox', { name: 'Adresse für die Scans' })).toBeTruthy()
})

it('folds the technical part away when the server is known', async () => {
  const { user } = await open('/settings/channels/new?way=mailbox')
  await user.type(await screen.findByRole('textbox', { name: 'Deine Mailadresse' }), 'mara@example.org{Enter}')
  expect(await screen.findByLabelText('Passwort')).toBeTruthy()
  expect(screen.queryByRole('textbox', { name: 'Mailserver' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Weitere Einstellungen' }))
  expect(screen.getByRole<HTMLInputElement>('textbox', { name: 'Mailserver' }).value).toBe('imap.example.org')
  expect(screen.getByRole('switch', { name: /^Steht im eigenen Netz/ })).toBeTruthy()
  await user.click(screen.getByRole('radio', { name: 'JMAP' }))
  expect(await screen.findByRole('textbox', { name: 'Adresse des Servers' })).toBeTruthy()
})

it('starts over when the sign-in has run out', async () => {
  const { user } = await open('/settings/channels/new?login=weg')
  await user.click(await screen.findByRole('button', { name: 'Neu anmelden' }))
  expect(await screen.findByText('Oder wähle deinen Anbieter')).toBeTruthy()
})

it('signs in again, and takes the new sign-in over once', async () => {
  const c = await mailbox()
  const update = vi.spyOn(api.channels, 'update')
  const { user, router } = await open(`/settings/channels/${c.id}`)
  expect(await screen.findByText('Anmeldung abgelaufen')).toBeTruthy()
  expect(screen.queryByText(/The sign-in at Google has ended/)).toBeNull()
  expect(screen.getByText(/Angemeldet als mara@example.org bei Google/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Neu anmelden bei Google' }))
  await waitFor(() => expect(leaveTo).toHaveBeenCalled())
  await router.navigate({ href: vi.mocked(leaveTo).mock.calls[0][0] })
  await waitFor(() => expect(screen.queryByText('Anmeldung abgelaufen')).toBeNull())
  await waitFor(() => expect(router.state.location.search).toEqual({}))
  expect(update).toHaveBeenCalledTimes(1)
  expect(await mailbox()).toMatchObject({ problem: null, config: { folder: 'Belege', auth: 'google' } })
})

it('says when it was another mailbox', async () => {
  const c = await mailbox()
  vi.spyOn(api.channels, 'update').mockRejectedValue(new ApiError(422, 'unprocessable', '', { login: 'other_mailbox' }))
  await open(`/settings/channels/${c.id}?login=x`)
  expect(await screen.findByText(/anderes Postfach als bisher/)).toBeTruthy()
})

it('takes a new password and a folder from the list', async () => {
  const c = await mailbox()
  const old = { ...c, problem: 'login_refused' as const, config: { host: 'imap.web.de', port: 993, username: 'mara@web.de', folder: 'INBOX', provider: 'webde', hasPassword: true } }
  vi.spyOn(api.channels, 'list').mockResolvedValue({ items: [old], total: 1, nextCursor: null })
  const update = vi.spyOn(api.channels, 'update')
  const { user } = await open(`/settings/channels/${c.id}`)
  expect(await screen.findByText(/Ist IMAP bei WEB.DE eingeschaltet/)).toBeTruthy()
  await user.type(screen.getByLabelText('Neues Passwort'), 'neu')
  await user.click(screen.getByRole('button', { name: 'Anmelden' }))
  await waitFor(() => expect(update).toHaveBeenCalledWith(c.id, { config: { host: 'imap.web.de', port: 993, username: 'mara@web.de', folder: 'INBOX', password: 'neu' } }))
  await user.click(screen.getByRole('button', { name: 'Aus Liste wählen' }))
  await user.click(await within(await screen.findByRole('dialog')).findByRole('radio', { name: /Schule/ }))
  expect(screen.getByRole<HTMLInputElement>('textbox', { name: 'Ordner' }).value).toBe('Schule')
})

it('looks through several folders of a mailbox with a list', async () => {
  const c = (await api.channels.list()).items.find((x) => x.kind === 'jmap')!
  const old = { ...c, config: { url: 'https://mail.example.org', username: 'mara@example.org', folder: '*', sinceDays: 0, choose: true, auth: 'server' } }
  vi.spyOn(api.channels, 'list').mockResolvedValue({ items: [old], total: 1, nextCursor: null })
  const update = vi.spyOn(api.channels, 'update')
  const { user } = await open(`/settings/channels/${c.id}`)
  const group = await screen.findByRole('group', { name: 'Ordner' })
  expect(within(group).getByText(/^Alle Ordner/)).toBeTruthy()
  await user.click(within(group).getByRole('button', { name: 'Ordner wählen' }))
  const dialog = within(await screen.findByRole('dialog'))
  // A single folder takes the place of all of them.
  await user.click(await dialog.findByRole('checkbox', { name: /Schule/ }))
  await user.click(dialog.getByRole('checkbox', { name: /^Posteingang/ }))
  await user.click(dialog.getByRole('checkbox', { name: /Belege/ }))
  await user.click(dialog.getByRole('checkbox', { name: /Belege/ }))
  expect(dialog.getByRole<HTMLInputElement>('checkbox', { name: /^Alle Ordner/ }).checked).toBe(false)
  await user.click(dialog.getByRole('button', { name: 'Übernehmen' }))
  expect(within(group).getAllByRole('listitem').map((x) => x.textContent)).toEqual(['Schule', 'Posteingang'])
  await user.click(screen.getByRole('button', { name: 'Speichern' }))
  await waitFor(() => expect(update).toHaveBeenCalled())
  const sent = update.mock.calls[0][1].config
  expect(sent).toMatchObject({ folders: ['Schule', 'INBOX'], choose: true })
  expect(sent).not.toHaveProperty('folder')
})

it('offers no address of its own while the server receives no mail', async () => {
  await fetch('/__mock/mail?on=false')
  const { user, router } = await open('/settings/channels/new?way=mailbox&provider=outlook')
  expect(await screen.findByText(/zum Beispiel bei Gmail oder GMX/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Eigene Mailadresse' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Anderer Anbieter' }))
  await screen.findByText('Oder wähle deinen Anbieter')

  // Also by its address, the way is closed.
  await router.navigate({ href: '/settings/channels/new?way=printer' })
  const closed = await screen.findByRole('list', { name: 'Noch nicht verfügbar' })
  expect(within(closed).getByText('Drucker, der Scans verschickt')).toBeTruthy()
  expect(within(closed).getByText('Eigene Mailadresse')).toBeTruthy()
  expect(within(closed).queryByRole('button')).toBeNull()
  expect(screen.getByRole('button', { name: /Postfach abholen/ })).toBeTruthy()
  expect(screen.getByRole('link', { name: /Anleitung für die Verwaltung/ }).getAttribute('href')).toBe('/api/v1/channels/guide')
})

it('does not let an address look healthy at which nothing can arrive', async () => {
  await fetch('/__mock/mail?on=false')
  const smtp = (await api.channels.list()).items.filter((c) => c.kind === 'smtp' && c.enabled)
  const { router } = await open('/settings/channels')
  expect(await screen.findAllByText('Empfängt noch keine Mails')).toHaveLength(smtp.length)
  await router.navigate({ href: `/settings/channels/${smtp[0].id}` })
  expect(await screen.findByText(/kommt nicht an/)).toBeTruthy()
  expect(screen.queryByText('Dokumente werden angenommen.')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Testen' })).toBeNull()
})

it('makes a list of an inbox, from which the person takes mails and takes them back', async () => {
  const create = vi.spyOn(api.channels, 'create')
  const login = await api.mailboxes.login({ provider: 'gmx', config: { username: 'mara@example.org', password: 'abcd efgh ijkl' } })
  const { user, router } = await open(`/settings/channels/new?login=${login.id}`)
  await user.click(await screen.findByRole('radio', { name: /^Posteingang/ }))
  expect(await screen.findByText(/Auf die Liste kommen/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Einrichten' }))
  await waitFor(() => expect(create).toHaveBeenCalled())
  expect(create.mock.calls[0][0]).toMatchObject({ config: { folder: 'INBOX', choose: true } })
  const { id } = await (create.mock.results[0].value as ReturnType<typeof api.channels.create>)

  expect(await screen.findByRole('heading', { name: '6 Mails von 2 Absendern passen' })).toBeTruthy()
  expect(router.state.location.search).toMatchObject({ view: 'mails' })

  // A rule says what it changes and can be undone.
  await user.click(within(screen.getByRole('radiogroup', { name: 'Mails von Hausverwaltung Lindner' })).getByRole('radio', { name: 'Keine Mail dieses Absenders übernehmen' }))
  expect(await screen.findByText('Hausverwaltung Lindner: 2 Mails fallen weg')).toBeTruthy()
  expect(await screen.findByRole('heading', { name: '4 Mails von 1 Absender passen' })).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Rückgängig' }))
  expect(await screen.findByRole('heading', { name: '6 Mails von 2 Absendern passen' })).toBeTruthy()

  // What was left out can be found and added, and says why it was left out.
  await user.click(screen.getByRole('button', { name: /^Passt nicht/ }))
  await user.type(screen.getByRole('searchbox'), 'apfel')
  await user.click(await screen.findByRole('button', { name: 'Mails von Oma Hilde zeigen' }))
  expect(await screen.findByText(/Kein Hinweis auf Rechnung/)).toBeTruthy()
  expect(screen.queryByText('Fotos vom Sonntag')).toBeNull()
  await user.click(screen.getByRole('button', { name: '„Rezept für Apfelkuchen“ nehmen' }))
  expect(await screen.findByRole('heading', { name: '7 Mails von 3 Absendern passen' })).toBeTruthy()

  // The AI is asked only when the person wants it.
  await user.click(screen.getByRole('button', { name: 'KI fragen' }))
  expect(await screen.findByRole('heading', { name: '9 Mails von 4 Absendern passen' })).toBeTruthy()

  await user.click(screen.getByRole('button', { name: '9 Mails übernehmen' }))
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Übernehmen' }))
  await waitFor(async () => expect(await api.channelMails.choices(id)).toMatchObject({ take: 0, taken: 9 }))
  await user.clear(screen.getByRole('searchbox'))
  await user.click(await screen.findByRole('button', { name: /^Übernommen/ }))
  await user.click(await screen.findByRole('button', { name: /^9 Mails vom .* zurücknehmen$/ }))
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rückgängig' }))
  await waitFor(async () => expect(await api.channelMails.choices(id)).toMatchObject({ take: 9, taken: 0 }))
})

it('takes every mail of a folder made for documents, and shows no list of somebody else', async () => {
  const create = vi.spyOn(api.channels, 'create')
  const login = await api.mailboxes.login({ provider: 'gmx', config: { username: 'mara@example.org', password: 'abcd efgh ijkl' } })
  const { user, router } = await open(`/settings/channels/new?login=${login.id}`)
  await user.click(await screen.findByRole('radio', { name: /^Belege/ }))
  expect(await screen.findByText(/Zuerst kommen/)).toBeTruthy()
  await user.click(screen.getByRole('radio', { name: 'Ich wähle aus' }))
  vi.spyOn(api.channelMails, 'choices').mockRejectedValue(new ApiError(404, 'not_found', ''))
  await user.click(screen.getByRole('button', { name: 'Einrichten' }))
  expect(await screen.findByText('Diese Liste gehört jemand anderem')).toBeTruthy()
  expect(create.mock.calls[0][0]).toMatchObject({ config: { folder: 'Belege', choose: true } })
  await user.click(screen.getByRole('link', { name: 'GMX' }))
  expect(await screen.findByRole('link', { name: 'Mails auswählen' })).toBeTruthy()
  expect(router.state.location.search).toEqual({})
})

it('signs in at the mail server and connects two mailboxes, each for its archive', async () => {
  const signIn = vi.spyOn(api.mailboxes, 'signIn')
  const connect = vi.spyOn(api.mailboxes, 'connect')
  const { user, router } = await open('/settings/channels/new?way=mailbox')
  await user.type(await screen.findByRole('textbox', { name: 'Deine Mailadresse' }), 'mara@example.org{Enter}')
  const button = await screen.findByRole('button', { name: 'Mit Mailserver anmelden' })
  expect(screen.getByText(/direkt bei mail\.example\.org an/)).toBeTruthy()
  // The password stays possible, below.
  expect(button.compareDocumentPosition(screen.getByLabelText('Passwort')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  await user.click(button)
  await waitFor(() => expect(leaveTo).toHaveBeenCalled())
  expect(signIn.mock.calls[0][0]).toMatchObject({ auth: 'server', host: 'mail.example.org', address: 'mara@example.org' })
  await router.navigate({ href: vi.mocked(leaveTo).mock.calls[0][0] })

  expect(await screen.findByRole('heading', { name: 'Welche Postfächer?' })).toBeTruthy()
  const own = await screen.findByRole('checkbox', { name: /mara@example\.org/ })
  expect(own.getAttribute('aria-checked')).toBe('true')
  await user.click(own)
  await user.click(screen.getByRole('button', { name: 'Verbinden' }))
  expect(await screen.findByText('Wähle mindestens ein Postfach.')).toBeTruthy()
  await user.click(own)
  await user.click(screen.getByRole('checkbox', { name: /verein@example\.org/ }))
  const archive = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Archiv für verein@example.org' })
  const other = [...archive.options].find((o) => o.value !== archive.value)!.value
  await user.selectOptions(archive, other)
  await user.click(screen.getByRole('button', { name: 'Verbinden' }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/settings/channels'))
  expect(connect.mock.calls[0][1]).toEqual([{ id: 'main', tenantId: expect.any(String) }, { id: 'club', tenantId: other }])
  const made = (await api.channels.list()).items.filter((c) => c.config.auth === 'server')
  expect(made.map((c) => [c.name, c.enabled, c.config.accountId])).toEqual([['mara@example.org', true, 'main'], ['verein@example.org', true, 'club']])
})

it('offers no sign-in where the mail server has none, and looks again when the person names another', async () => {
  const { user } = await open('/settings/channels/new?way=mailbox&provider=other')
  const server = await screen.findByRole('textbox', { name: 'Mailserver' })
  await user.type(address(), 'mara@example.net')
  await user.type(server, 'imap.example.net')
  await user.type(screen.getByLabelText('Passwort'), 'x')
  await waitFor(() => expect(screen.queryByText(/Wir schauen nach/)).toBeNull())
  expect(screen.queryByRole('button', { name: 'Mit Mailserver anmelden' })).toBeNull()
  await user.clear(server)
  await user.type(server, 'mail.example.org')
  await user.tab()
  expect(await screen.findByRole('button', { name: 'Mit Mailserver anmelden' })).toBeTruthy()
})

it('signs in at the own mail server with one tap', async () => {
  const signIn = vi.spyOn(api.mailboxes, 'signIn')
  const { user } = await open('/settings/channels/new?way=mailbox')
  await user.click(await screen.findByRole('button', { name: /Vereinspost/ }))
  await waitFor(() => expect(leaveTo).toHaveBeenCalledOnce())
  expect(signIn).toHaveBeenCalledWith({ auth: 'server', host: 'mail.example.org' })
})
