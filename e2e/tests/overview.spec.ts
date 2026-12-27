import { readFileSync } from 'node:fs'
import { expect, test } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('a bill that is due is ticked off, and a reminder is made', async ({ mara: page, api }) => {
  const title = `Pflasterarbeiten ${word()}`
  await api.file(title, pdf(invoice(title)))
  await page.goto('/deadlines')
  await expect(page.getByText('Reparatur Thermostatventil').first()).toBeVisible()
  await page.getByRole('button', { name: new RegExp(`${title}.*abhaken`) }).or(page.getByRole('checkbox', { name: new RegExp(`${title}.*abhaken`) })).click()
  await expect(page.getByText(`„${title}“ ist erledigt`)).toBeVisible()
  await page.getByRole('tab', { name: 'Erledigt' }).click()
  await expect(page.getByRole('tabpanel').getByText(title)).toBeVisible()

  await page.getByRole('button', { name: 'Erinnerung', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'Erinnerung anlegen' })
  await dialog.getByPlaceholder('Titel, Absender, Betrag').fill(title)
  await dialog.getByRole('listitem').filter({ hasText: title }).getByRole('button').click()
  await dialog.getByRole('button', { name: 'In einer Woche' }).or(dialog.getByRole('radio', { name: 'In einer Woche' })).click()
  await dialog.getByLabel('Woran?').fill('Fugen ansehen')
  await dialog.getByRole('button', { name: 'Erinnern' }).click()
  await page.getByRole('tab', { name: 'Offen' }).click()
  await expect(page.getByText('Fugen ansehen')).toBeVisible()
})

test('the statistics add up and lead to the documents', async ({ mara: page, api }) => {
  await page.goto('/stats')
  await expect(page.getByRole('heading', { name: 'Ausgaben' })).toBeVisible()
  await expect(page.locator('main')).toContainText('Strom')
  await expect(page.locator('main')).toContainText('Stadtwerke Lindental GmbH')
  await page.getByRole('button', { name: 'An wen als Tabelle zeigen' }).click()
  const row = page.getByRole('row').filter({ hasText: 'Glasfaser Lindental GmbH' })
  await expect(row).toContainText('359,20 €') // eight months of 44,90
  // It comes every month, whatever period is chosen.
  await page.getByRole('list', { name: 'Was regelmäßig kommt' }).getByRole('button', { name: /Glasfaser Lindental GmbH/ }).click()
  await expect(page).toHaveURL(/\/archive\?.*correspondent=/)
  await expect(page.locator('main')).toContainText('Glasfaser Lindental GmbH')
  expect(api).toBeTruthy()
})

test('the numbers about filing lead to the documents', async ({ mara: page }) => {
  await page.goto('/stats')
  await page.getByRole('tab', { name: 'Ablage' }).click()
  await expect(page).toHaveURL(/view=filing/)
  await expect(page.getByRole('heading', { name: 'Im Moment' })).toBeVisible()
  await page.getByRole('button', { name: 'Größte Dokumente' }).click()
  const links = page.getByRole('dialog').getByRole('link')
  await expect(links.first()).toBeVisible()
  await links.first().click()
  await expect(page).toHaveURL(/\/documents\//)
  await expect(page.getByRole('dialog')).toHaveCount(0) // the address changes before the page does
  await page.goBack()
  await expect(page.getByRole('tab', { name: 'Ablage', selected: true })).toBeVisible()
})

test('questions to Fips are counted for the person alone', async ({ mara: page }) => {
  await page.goto('/stats?view=fips')
  await expect(page.getByRole('heading', { name: 'Deine Fragen an Fips' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Nur eigene' })).toHaveCount(0)
})

test('an export is made and downloaded', async ({ mara: page }) => {
  await page.goto('/settings/export')
  await page.getByRole('combobox', { name: 'Wessen Dokumente?' }).selectOption({ label: 'Keramikwerkstatt Winterfeld' })
  await page.getByRole('button', { name: 'Export starten' }).click()
  const link = page.getByRole('link', { name: /Herunterladen/ }).first()
  await expect(link).toBeVisible({ timeout: 25_000 })
  const [download] = await Promise.all([page.waitForEvent('download'), link.click()])
  const file = readFileSync(await download.path())
  expect(file.length).toBeGreaterThan(5000)
  expect(download.suggestedFilename()).toMatch(/\.zip$/)
  expect(file.subarray(0, 4).toString('latin1')).toBe('PK\x03\x04')
})
