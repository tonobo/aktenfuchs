import { act, cleanup, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { emptyBackup, PROOF } from '../../../../mock/backup.ts'
import { api, keys } from '@/api'
import { queryClient } from '@/app/session'
import { UnsavedGuard, wouldLose } from '@/app/unsaved'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { testRouter } from '../../deadlines/test-router'
import { SettingsPage } from '../index'
import { checkCharacter, keyMistake } from './key'
import { regionOf, tidyAddress } from './place'

const KEY = /^AFR1(-[0-9A-HJKMNP-TV-Z]{5}){13}$/
let server: ReturnType<typeof useMockServer>
let user: UserEvent

beforeEach(() => {
  server = useMockServer()
  user = userEvent.setup()
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  width(1024)
})

/** Without a backup, as on a new server. */
const none = () => void Object.assign(server.backup(), emptyBackup())

async function open() {
  const { router, element } = testRouter(() => <><SettingsPage /><UnsavedGuard /><Toaster /></>, '/settings/admin/backup')
  await renderWithApp(element)
  return router
}
/** The page is loaded again: only what the server knows is left. */
async function reload() {
  cleanup()
  queryClient.clear()
  await open()
}
const width = (px: number) => act(() => {
  (window as unknown as { happyDOM: { setViewport: (v: { width: number }) => void } }).happyDOM.setViewport({ width: px })
})
const button = (name: string | RegExp) => screen.findByRole('button', { name })
const click = async (name: string | RegExp) => user.click(await button(name))
const type = async (label: string | RegExp, text: string) => {
  const field = await screen.findByLabelText(label)
  await user.clear(field)
  await user.type(field, text)
}
const shownKey = async () => {
  const code = await screen.findByRole('img', { name: KEY })
  return code.getAttribute('aria-label') ?? ''
}

async function fillPlace(bucket: string, secret = 'geheim/123') {
  await type(/^Adresse des Speichers/, 'eu1.example.org/')
  await type('Name des Buckets', bucket)
  await type(/^Kennung/, 'EXAMPLEKEY')
  await type(/^Geheimer Schlüssel/, secret)
}

/** Nothing of a secret may be anywhere but in the component. */
function expectNoTrace(...secrets: string[]) {
  const cached = JSON.stringify([
    queryClient.getQueryCache().getAll().map((q) => q.state.data),
    queryClient.getMutationCache().getAll().map((m) => [m.state.variables, m.state.data]),
    { ...localStorage }, { ...sessionStorage }, server.requests, location.href,
  ])
  for (const s of secrets) expect(cached).not.toContain(s)
}

it('sets up a backup, also with a reload in the middle and a wrong key', async () => {
  none()
  await open()
  await click('Los geht es')
  await click('Prüfen und speichern')
  expect((await screen.findAllByText('Das fehlt noch.')).length).toBe(4)
  await fillPlace('mein-backup', 'wrong')
  expect(screen.getByLabelText<HTMLInputElement>(/^Region/).value).toBe('eu1')
  await click('Prüfen und speichern')
  expect(await screen.findByText(/passen nicht zusammen/)).toBeTruthy()
  expect(server.backup().status.targets).toHaveLength(0)
  await type(/^Geheimer Schlüssel/, 'geheim/123')
  await click('Prüfen und speichern')

  expect(await screen.findByText('Geschützt: Gesperrtes kann niemand löschen')).toBeTruthy()
  expect(screen.getByText(/verschwindet nach 30 Tagen/)).toBeTruthy()
  expectNoTrace('geheim/123')
  await click('Weiter zu den Schlüsseln')
  await click('2 Schlüssel erstellen')
  const lost = await shownKey()
  expect(lost).toMatch(KEY)
  expect(screen.getByRole('heading', { name: /Bewahr diesen Schlüssel auf: Ausdruck zu Hause/ })).toBe(document.activeElement)
  expectNoTrace(lost)
  expect(wouldLose()).toBe(true) // the browser asks as well

  await reload()
  expect(await screen.findByText('Noch wird nichts gesichert')).toBeTruthy()
  expect(document.body.textContent).not.toContain(lost.split('-')[1])
  // One of them was kept, the other was never seen.
  await click('Schlüssel „Ausdruck zu Hause“ bestätigen')
  await user.type(await screen.findByLabelText(/^Wiederherstellungsschlüssel/, { selector: 'textarea' }), lost.toLowerCase())
  await click('Prüfen')
  await waitFor(() => expect(screen.getAllByText('Noch nicht bestätigt')).toHaveLength(1))
  await click('Neue Schlüssel erstellen')
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Neue Schlüssel erstellen' }))
  await click('Weiter zu den Schlüsseln')
  await click('2 Schlüssel erstellen')

  const first = await shownKey()
  await click('Ich habe ihn aufbewahrt')
  expect(screen.queryByRole('img', { name: KEY })).toBeNull() // typed in from where it was kept, not from the page
  const field = await screen.findByLabelText(/^Wiederherstellungsschlüssel/, { selector: 'textarea' })
  const wrong = first.replace(/-(.)/, (_, c: string) => `-${c === '7' ? '8' : '7'}`)
  await user.type(field, wrong)
  await click('Prüfen')
  expect(await screen.findByText(/In Gruppe 1 von 13/)).toBeTruthy()
  await user.clear(field)
  await user.type(field, lost)
  await click('Prüfen')
  expect(await screen.findByText(/Das ist ein anderer Schlüssel/)).toBeTruthy()
  expect(server.backup().status.keys.every((k) => k.confirmedAt === null)).toBe(true)
  await click('Schlüssel noch einmal zeigen')
  expect(await shownKey()).toBe(first)
  await click('Ich habe ihn aufbewahrt')
  await user.type(await screen.findByLabelText(/^Wiederherstellungsschlüssel/, { selector: 'textarea' }), first)
  await click('Prüfen')

  await screen.findByRole('heading', { name: /Bei jemandem, dem ich vertraue/ })
  const second = await shownKey()
  expect(second).not.toBe(first)
  await click('Ich habe ihn aufbewahrt')
  await user.type(await screen.findByLabelText(/^Wiederherstellungsschlüssel/, { selector: 'textarea' }), second)
  await click('Prüfen')
  expect(await screen.findByText('Geschafft, die Sicherung ist eingerichtet')).toBeTruthy()
  expect(server.requests.some((r) => r.startsWith('POST') && r.endsWith('/run'))).toBe(true)
  await waitFor(() => expect(server.backup().status.targets[0]?.snapshots).toBe(1))
  expect(wouldLose()).toBe(false)
  expectNoTrace(first, second, lost, 'geheim/123')
}, 60_000)

it('asks before a key that was not kept is left', async () => {
  none()
  width(400)
  const router = await open()
  const place = { endpoint: 'https://s3.example.org', region: 'eu-1', bucket: 'b' }
  await api.backup.addTarget({ name: 'b', place, accessKeyId: 'x', secretAccessKey: 'y' })
  await queryClient.invalidateQueries({ queryKey: keys.adminBackup() })
  expect(await screen.findByText('Es gibt keine Regel zum Aufräumen')).toBeTruthy()
  await click('Regel einrichten')
  await waitFor(() => expect(screen.queryByText('Es gibt keine Regel zum Aufräumen')).toBeNull())
  await click('Weiter zu den Schlüsseln')
  await click('2 Schlüssel erstellen')
  const key = await shownKey()
  void router.navigate({ to: '/' } as never)
  const ask = await screen.findByRole('alertdialog')
  expect(within(ask).getByText(/nie wieder angezeigt/)).toBeTruthy()
  await user.click(within(ask).getByRole('button', { name: 'Abbrechen' }))
  expect(await shownKey()).toBe(key)
  // Turning a phone changes the layout, not what is on the page.
  expect(screen.queryByRole('navigation', { name: 'Einstellungen' })).toBeNull()
  width(1024)
  expect(await screen.findByRole('navigation', { name: 'Einstellungen' })).toBeTruthy()
  expect(await shownKey()).toBe(key)
}, 30_000)

it('does not use storage without protection unless somebody insists', async () => {
  none()
  await open()
  await click('Los geht es')
  await fillPlace('open-bucket')
  await click('Prüfen und speichern')
  expect(await screen.findByText('Nicht geschützt')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Weiter zu den Schlüsseln' })).toBeNull()
  await click('Trotzdem nutzen')
  expect(server.backup().status.targets[0]?.allowUnlocked).toBe(false)
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Trotzdem nutzen' }))
  expect(await button('Weiter zu den Schlüsseln')).toBeTruthy()
}, 30_000)

it('says why a rule cannot be set, and goes on without it', async () => {
  none()
  await open()
  await click('Los geht es')
  await fillPlace('rules-bucket')
  await click('Prüfen und speichern')
  expect(await screen.findByText(/hat schon eigene Regeln/)).toBeTruthy()
  await user.click(screen.getByRole('checkbox', { name: /aufräumen/ }))
  await click('Prüfen und speichern')
  expect(await button('Weiter zu den Schlüsseln')).toBeTruthy()
}, 30_000)

it('looks after a backup that runs', async () => {
  const print = vi.fn()
  vi.stubGlobal('print', print)
  await open()
  const [target] = server.backup().status.targets
  await click('Jetzt sichern')
  await waitFor(() => expect(target?.snapshots).toBe(10))
  // The last two keys stay.
  await click('Schlüssel „Tresor“ entfernen')
  expect(await screen.findByText(/Füg zuerst einen neuen hinzu/)).toBeTruthy()

  await click(/^Blatt für den Notfall/)
  await type(/^Kennung/, 'EXAMPLEKEY')
  await type(/^Geheimer Schlüssel/, 'lesen/456')
  await click('Blatt erstellen')
  expect(await screen.findByText(/darf auch schreiben/)).toBeTruthy()
  await type(/^Kennung/, 'EXAMPLEREADKEY')
  await click('Blatt erstellen')
  const code = await screen.findByText(/^aktenfuchs-backup:\?/)
  expect(code.textContent).toContain('lesen%2F456')
  expectNoTrace('lesen%2F456', 'lesen/456')
  await click('Drucken')
  expect(print).toHaveBeenCalledTimes(1)
  expect(document.querySelector('.print-only .secret')?.textContent).toBe(code.textContent)
  await click('Fertig')
  await waitFor(() => expect(document.querySelector('.print-only')).toBeNull())
  expect(document.body.textContent).not.toContain('lesen%2F456')

  await click(/^Zugangsschlüssel ändern/)
  await type(/^Kennung/, 'NEWKEY')
  await type(/^Geheimer Schlüssel/, 'neu/789')
  await click('Prüfen und ersetzen')
  expect(await screen.findByText(/Lösch jetzt den alten/)).toBeTruthy()
  expectNoTrace('neu/789')

  await click(/^Probe bestätigen/)
  await type('Code', 'falsch')
  await click('Bestätigen')
  expect(await screen.findByText(/gibt es keine Sicherung/)).toBeTruthy()
  await type('Code', PROOF)
  await click('Bestätigen')
  expect(await screen.findByText('Die Probe ist bestätigt')).toBeTruthy()

  await click(/^Speicherort entfernen/)
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Speicherort entfernen' }))
  expect(await screen.findByText(/keinen Speicherort mehr/)).toBeTruthy()
}, 60_000)

it('adds a recovery key with one that exists', async () => {
  const old = `AFR1-${Array.from({ length: 13 }, (_, g) => `0000${checkCharacter(g, '0000')}`).join('-')}`
  server.backup().texts.set(server.backup().status.keys[0].id, old)
  await open()
  await click('Schlüssel hinzufügen')
  await type(/^Name des Schlüssels/, 'Schließfach')
  await user.type(await screen.findByLabelText(/^Ein vorhandener/), old)
  await click('Schlüssel erstellen')
  const key = await shownKey()
  // Left before it was confirmed: it can be confirmed later, or removed.
  await reload()
  expect(await screen.findByText('Noch nicht bestätigt')).toBeTruthy()
  expect(await button('Schlüssel „Schließfach“ entfernen')).toBeTruthy()
  await click('Schlüssel „Schließfach“ bestätigen')
  await user.type(await screen.findByLabelText(/^Wiederherstellungsschlüssel/, { selector: 'textarea' }), key)
  await click('Prüfen')
  await waitFor(() => expect(screen.queryByText('Noch nicht bestätigt')).toBeNull())
  expect(server.backup().status.keys.filter((k) => k.confirmedAt)).toHaveLength(3)
  expectNoTrace(old, key)
  await click('Schlüssel „Tresor“ entfernen')
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Entfernen' }))
  await waitFor(() => expect(server.backup().status.keys.map((k) => k.name)).not.toContain('Tresor'))
}, 60_000)

it('knows the check characters of the server', () => {
  // Made by internal/backup/keys.
  const real = 'AFR1-0440G-Y5GXG-4GNKQ-4EA02-8X75P-AQ33Y-D9RQG-GZW6C-HPA9Q-Q8N9E-P2VVM-XHECB-TFD0W'
  expect(keyMistake(real)).toBeNull()
  expect(keyMistake(real.toLowerCase().replaceAll('-', ' '))).toBeNull()
  expect(keyMistake(real.replaceAll('0', 'o'))).toBeNull()
  expect(keyMistake(real.replace('8X75P', '8X57P'))).toEqual({ what: 'group', group: 5 })
  expect(keyMistake(real.replace('GZW6C-HPA9Q', 'HPA9Q-GZW6C'))).toEqual({ what: 'group', group: 8 })
  expect(keyMistake(real.slice(0, -3))).toEqual({ what: 'length' })
  expect(keyMistake(' ')).toEqual({ what: 'empty' })
})

it('takes an address as people copy it', () => {
  expect(tidyAddress(' eu1.example.org/ ')).toBe('https://eu1.example.org')
  expect(tidyAddress('http://x.example')).toBe('http://x.example')
  expect(['https://eu1.example.org', 'https://s3.eu-central-1.example.com', 'https://s3.example.org'].map(regionOf)).toEqual(['eu1', 'eu-central-1', ''])
})

it('takes the empty answer to a request for a backup', async () => {
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(null, { status: 202 }))
  await expect(api.backup.run('x')).resolves.toBeUndefined()
})
