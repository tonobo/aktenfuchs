import { expect, test } from '../fixtures.ts'

test('signing in, a wrong password, signing out', async ({ as, demo, allow, phone }) => {
  allow(/^401 (GET|POST) /)
  const page = await as(null)
  await page.goto('/deadlines')
  await expect(page.getByRole('heading', { name: 'Willkommen zurück' })).toBeVisible()
  await page.getByLabel('E-Mail-Adresse').fill(demo.logins[1]!.email)
  await page.getByLabel('Passwort', { exact: true }).fill('falsch-geraten')
  await page.getByRole('button', { name: 'Anmelden' }).click()
  await expect(page.getByText('E-Mail-Adresse oder Passwort stimmen nicht.')).toBeVisible()

  await page.getByLabel('Passwort', { exact: true }).fill(demo.password)
  await page.getByRole('button', { name: 'Anmelden' }).click()
  // Back to where it began.
  await expect(page.getByRole('heading', { name: 'Fristen', level: 1 })).toBeVisible()
  await expect(page).toHaveURL(/\/deadlines/)

  if (phone) await page.getByRole('button', { name: 'Mehr' }).click()
  else await page.getByRole('button', { name: /Jannis Winterfeld|Konto/ }).click()
  await page.getByText('Abmelden').click()
  await expect(page.getByRole('heading', { name: 'Willkommen zurück' })).toBeVisible()
  await page.goto('/archive')
  await expect(page.getByRole('heading', { name: 'Willkommen zurück' })).toBeVisible()
})

test('a new person signs in and switches the language', async ({ mara, as, allow }) => {
  allow(/^401 (GET|POST) /)
  const email = `gast-${Date.now()}@winterfeld.example`
  await mara.goto('/settings/admin')
  await mara.getByRole('button', { name: 'Benutzer anlegen' }).click()
  const dialog = mara.getByRole('dialog')
  await dialog.getByLabel('Name').fill('Greta Sommer')
  await dialog.getByLabel('Mailadresse').fill(email)
  await dialog.getByLabel('Passwort (freiwillig)').fill('ein-langes-passwort')
  await dialog.getByRole('button', { name: 'Anlegen' }).click()
  await expect(mara.getByText('Greta Sommer ist angelegt')).toBeVisible()

  const page = await as(null)
  await page.goto('/')
  await page.getByLabel('E-Mail-Adresse').fill(email)
  await page.getByLabel('Passwort', { exact: true }).fill('ein-langes-passwort')
  await page.getByRole('button', { name: 'Anmelden' }).click()
  await expect(page.getByRole('heading', { name: 'Eingang' })).toBeVisible()
  // Nothing of the family is visible to a new person.
  await page.goto('/archive')
  await expect(page.getByRole('heading', { name: 'Archiv', exact: true })).toBeVisible()
  await expect(page.getByText('Stromrechnung')).toHaveCount(0)

  await page.goto('/settings/profile')
  await page.getByRole('radio', { name: 'English' }).click()
  await expect(page.getByRole('heading', { name: 'Settings' }).or(page.getByRole('heading', { name: 'Profile and app' })).first()).toBeVisible()
  await page.reload()
  await expect(page.locator('html')).toHaveAttribute('lang', 'en')
  await page.goto('/deadlines')
  await expect(page.getByRole('heading', { name: 'Deadlines' })).toBeVisible()
})
