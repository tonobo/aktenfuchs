import { expect, test } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('without a connection the app opens, keeps an upload and sends it later', async ({ mara: page }) => {
  const company = `${word()} Reifen GmbH`
  await page.goto('/upload')
  await expect(page.getByRole('heading', { name: 'Hochladen' })).toBeVisible()
  await page.evaluate(async () => void (await navigator.serviceWorker.ready))
  await expect.poll(() => page.evaluate(() => navigator.serviceWorker.controller !== null)).toBe(true)

  await page.context().setOffline(true)
  await expect(page.getByText(/^Keine Verbindung\./).first()).toBeVisible()
  await page.locator('input[type=file]').setInputFiles({ name: 'reifen.pdf', mimeType: 'application/pdf', buffer: pdf(invoice(company)) })
  await page.locator('main').getByRole('button', { name: 'Hochladen', exact: true }).click()
  await expect(page.getByText('Wartet auf die Verbindung')).toBeVisible()
  // The shell comes from the device, and the file is still there after a restart.
  await page.reload()
  await expect(page.getByRole('heading', { name: /Keine Verbindung|Hochladen/ }).first()).toBeVisible()
  await expect(page.getByText(/wartet auf den Upload|^Wartet/).first()).toBeVisible()

  await page.context().setOffline(false)
  await page.goto('/inbox')
  await expect(page.locator('main').getByText(company).or(page.locator(`main input[value*="${company}"]`)).first()).toBeVisible({ timeout: 20_000 })
})
