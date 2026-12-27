import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { testRouter } from '../deadlines/test-router'
import { parseCap } from './amount'
import { SettingsPage } from './index'

beforeEach(() => {
  useMockServer()
})

async function open(path: string) {
  await renderWithApp(testRouter(() => <><SettingsPage /><Toaster /></>, path).element)
  return userEvent.setup()
}
const person = async (name: string) => (await api.ai.costs()).items.find((p) => p.name.startsWith(name))

it('reads amounts like people write them', () => {
  expect(['', ' 5 ', '2,50', '0.5', '0'].map(parseCap)).toEqual([null, 5, 2.5, 0.5, 0])
  expect(['-1', '5 €', '1.234,50', '2,505', 'viel'].map(parseCap)).toEqual([undefined, undefined, undefined, undefined, undefined])
})

it('shows what this month has cost and what is left', async () => {
  await open('/settings/ai')
  expect(await screen.findByText(/^4,18/)).toBeTruthy()
  expect(screen.getByText(/^noch 0,82/)).toBeTruthy()
  expect(screen.getByText(/^unter 0,01/)).toBeTruthy()
  expect(screen.getByText(/Geschätzt nach den Preislisten/)).toBeTruthy()
})

it('says until when it rests, and who can change that', async () => {
  await api.ai.person((await person('Mara'))!.userId!, { capMode: 'own', cap: 1 })
  await open('/settings/ai')
  expect(await screen.findByText('Deine Monatsgrenze ist erreicht')).toBeTruthy()
  expect(screen.getByText(/oder du erhöhst sie in der Verwaltung/)).toBeTruthy()
})

it('lets an admin allow somebody and give them a limit of their own', async () => {
  const greta = (await api.ai.costs()).items.find((p) => !p.allowed)!
  const user = await open('/settings/admin')
  await user.click(await screen.findByRole('button', { name: /Nicht freigeschaltet/ }))
  const sheet = await screen.findByRole('dialog')
  await user.click(within(sheet).getByRole('switch', { name: /Darf KI nutzen/ }))
  await waitFor(async () => expect((await person(greta.name))?.allowed).toBe(true))
  await user.click(within(sheet).getByRole('radio', { name: /Eigene Grenze/ }))
  await user.click(within(sheet).getByRole('button', { name: 'Speichern' }))
  expect(await within(sheet).findByText(/Gib einen Betrag/)).toBeTruthy()
  await user.type(within(sheet).getByRole('textbox', { name: 'Betrag im Monat' }), '2,50')
  await user.click(within(sheet).getByRole('button', { name: 'Speichern' }))
  await waitFor(async () => expect(await person(greta.name)).toMatchObject({ capMode: 'own', cap: 2.5 }))
})

it('sets the limits for everybody, and empty means none', async () => {
  const user = await open('/settings/admin')
  await user.click(await screen.findByRole('button', { name: 'Regeln' }))
  const dialog = await screen.findByRole('dialog')
  const each = within(dialog).getByRole('textbox', { name: 'Grenze im Monat für jede Person' })
  await user.clear(each)
  await user.type(each, '7,5')
  await user.clear(within(dialog).getByRole('textbox', { name: 'Grenze im Monat für den ganzen Server' }))
  await user.click(within(dialog).getByRole('button', { name: 'Speichern' }))
  await waitFor(async () => expect(await api.ai.costs()).toMatchObject({ userCap: 7.5, totalCap: null }))
})

it('names the limit that everybody starts with, until an admin has said that it fits', async () => {
  const user = await open('/settings/admin')
  expect(await screen.findByText(/Für den Anfang gilt eine Grenze von 20/)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Passt so' }))
  await waitFor(() => expect(screen.queryByText(/Für den Anfang/)).toBeNull())
  expect(await api.ai.costs()).toMatchObject({ totalCap: 20, totalCapChosen: true })
})

it('sets up an own AI: tests it, says what works, and saves only what was tested', async () => {
  const user = await open('/settings/ai')
  await user.click(await screen.findByRole('button', { name: 'Eigene KI einrichten' }))
  const dialog = await screen.findByRole('dialog')
  const key = within(dialog).getByLabelText('Schlüssel')
  expect(within(dialog).getByRole('button', { name: 'Testen' })).toHaveProperty('disabled', true)
  await user.type(key, 'wrong')
  await user.click(within(dialog).getByRole('button', { name: 'Testen' }))
  expect(await within(dialog).findByText('Der Schlüssel wird nicht angenommen.')).toBeTruthy()
  expect(within(dialog).queryByRole('button', { name: 'Speichern' })).toBeNull()

  await user.click(within(dialog).getByRole('radio', { name: /Anderer Anbieter/ }))
  await user.clear(key)
  await user.type(within(dialog).getByLabelText('Adresse'), 'https://simple.example.org/v1/')
  await user.type(within(dialog).getByLabelText('Schlüssel'), 'k-1')
  await user.click(within(dialog).getByRole('button', { name: 'Modelle laden' }))
  await user.selectOptions(await within(dialog).findByRole('combobox', { name: 'Modell für Fragen' }), 'example/large')
  await user.click(within(dialog).getByRole('button', { name: 'Testen' }))
  expect(await within(dialog).findByText('Damit geht es')).toBeTruthy()
  expect(within(dialog).getByText(/Das passende Modell fehlt/)).toBeTruthy()
  // A change needs another test.
  await user.type(within(dialog).getByLabelText('Schlüssel'), '2')
  expect(within(dialog).queryByRole('button', { name: 'Speichern' })).toBeNull()
  await user.click(within(dialog).getByRole('button', { name: 'Testen' }))
  await user.click(await within(dialog).findByRole('button', { name: 'Speichern' }))
  expect(await screen.findByText(/gehen an simple\.example\.org, nie ersatzweise/)).toBeTruthy()
  expect(await api.ai.mine()).toMatchObject({ own: { kind: 'other', modelChat: 'example/large', meaning: false }, tenants: expect.arrayContaining([expect.objectContaining({ person: true, goes: 'mine' })]) })
})

it('says whose documents go where, and lets shared ones be read by the AI of others', async () => {
  await api.ai.saveOwn({ kind: 'hetzner', key: 'k' })
  const user = await open('/settings/ai')
  const list = await screen.findByRole('list', { name: 'Wohin Dokumente gehen' })
  const managed = (await api.ai.mine()).tenants.find((x) => !x.person)!
  await user.click(within(list).getByRole('button', { name: new RegExp(managed.name) }))
  const sheet = await screen.findByRole('dialog')
  await user.click(within(sheet).getByRole('radio', { name: /Deine eigene KI/ }))
  await user.click(within(sheet).getByRole('switch', { name: /KI anderer/ }))
  await waitFor(async () => expect((await api.ai.mine()).tenants.find((x) => x.id === managed.id)).toMatchObject({ goes: 'mine', others: true }))
})

it('rests with the limit and the switch of an own AI, and can be removed', async () => {
  await api.ai.saveOwn({ kind: 'hetzner', key: 'k' })
  await api.ai.capOwn(0.5)
  const user = await open('/settings/ai')
  expect(await screen.findByText('Deine eigene Grenze ist erreicht')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Entfernen' }))
  await user.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Entfernen' }))
  await waitFor(async () => expect((await api.ai.mine()).own).toBeNull())
  expect(await screen.findByText(/^4,18/)).toBeTruthy()
})
