import { expect, test } from '../fixtures.ts'
import { word } from '../paper.ts'

test('somebody waits, is let in, and loses access again', async ({ mara, as, api, allow }) => {
  allow(/^40[13] /)
  const name = `Tilda ${word()}`
  const email = `tilda-${Date.now()}@winterfeld.example`
  const password = 'ein-langes-passwort'
  // Without a sign-on service nobody waits by themselves.
  const { id } = await api.call<{ id: string }>('POST', '/admin/users', { name, email, password })
  await api.call('PATCH', `/admin/users/${id}`, { disabled: true })
  await api.call('PATCH', `/admin/users/${id}`, { waiting: true })

  const page = await as(null)
  await page.goto('/deadlines')
  await page.getByLabel('E-Mail-Adresse').fill(email)
  await page.getByLabel('Passwort', { exact: true }).fill(password)
  await page.getByRole('button', { name: 'Anmelden' }).click()
  await expect(page.getByRole('heading', { name: 'Mara Winterfeld muss dich noch freischalten' })).toBeVisible()
  await page.goto('/archive')
  await expect(page.getByRole('heading', { name: /noch freischalten/ })).toBeVisible()

  await mara.goto('/settings/admin')
  const row = mara.getByRole('list', { name: 'Warten auf Freischaltung' }).getByRole('listitem').filter({ hasText: name })
  await row.getByRole('switch', { name: /^KI auf Kosten/ }).click()
  await row.getByRole('button', { name: `${name} freischalten` }).click()
  await expect(mara.getByText(`${name} ist freigeschaltet`)).toBeVisible()

  // The page moves on by itself, to where it began.
  await expect(page.getByRole('heading', { name: 'Archiv', level: 1 })).toBeVisible()

  await mara.getByRole('button', { name: new RegExp(`^${name}.*@`) }).click()
  await expect(mara.getByRole('switch', { name: /^KI auf Kosten/ })).toBeChecked()
  await mara.getByRole('switch', { name: /^Darf sich anmelden/ }).click()
  await expect(page.getByRole('heading', { name: 'Willkommen zurück' })).toBeVisible()
})
