import { expect, test, type Doc } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('two single pages become one document, and two again', async ({ mara: page, api }) => {
  const name = word()
  const [first, second] = [`Blatt eins ${name}`, `Blatt zwei ${name}`]
  const one = await api.file(first, pdf(invoice(first)))
  const two = await api.file(second, pdf([`Fortsetzung ${name}`]))
  await page.goto(`/documents/${one.id}`)
  await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Zusammenfügen' }).click()
  const dialog = page.getByRole('dialog', { name: 'Dokumente zusammenfügen' })
  await dialog.getByLabel('Dokument hinzufügen').fill(second)
  await dialog.getByText(second).first().click()
  await dialog.getByRole('button', { name: '2 Dokumente zusammenfügen' }).click()

  const parts = page.getByRole('region', { name: 'Besteht aus' })
  await expect(parts.getByRole('listitem')).toHaveCount(2)
  const whole = page.url().split('/').at(-1)!
  await expect.poll(async () => (await api.call<Doc>('GET', `/documents/${whole}`)).status).not.toBe('processing')
  await parts.getByRole('link', { name: second }).click()
  await expect(page.getByText('Das ist ein Teil von')).toBeVisible()
  await page.screenshot({ path: test.info().outputPath('part.png') })
  await page.goto('/archive')
  await expect(page.locator('main').getByRole('link').filter({ hasText: second })).toHaveCount(0)

  await page.goto(`/documents/${whole}`)
  await parts.scrollIntoViewIfNeeded()
  await page.screenshot({ path: test.info().outputPath('whole.png') })
  await parts.getByRole('button', { name: 'Wieder trennen' }).click()
  await expect(page.getByText('Getrennt, 2 Dokumente sind wieder da')).toBeVisible()
  await expect.poll(async () => (await api.call<Doc>('GET', `/documents/${two.id}`)).status).toBe('filed')
})

test('pages are chosen in the archive and joined in the right order', async ({ mara: page, api }) => {
  const name = word()
  const [first, second] = [`Seite A ${name}`, `Seite B ${name}`]
  for (const title of [first, second]) await api.file(title, pdf([title]))
  await page.goto(`/archive?q=${name}`)
  await page.locator('main').getByRole('button', { name: 'Auswählen' }).first().click()
  for (const title of [second, first]) await page.getByRole('checkbox', { name: `${title} auswählen` }).click()
  await page.getByRole('toolbar', { name: 'Aktionen für die Auswahl' }).getByRole('button', { name: 'Mehr' }).click()
  await page.getByRole('menuitem', { name: 'Zusammenfügen' }).click()
  const dialog = page.getByRole('dialog', { name: 'Dokumente zusammenfügen' })
  await dialog.getByRole('button', { name: `${first}` }).first().click()
  await page.screenshot({ path: test.info().outputPath('order.png') })
  await dialog.getByRole('button', { name: '2 Dokumente zusammenfügen' }).click()
  const parts = page.getByRole('region', { name: 'Besteht aus' }).getByRole('listitem')
  await expect(parts).toHaveCount(2)
  await expect(parts.first()).toContainText(first)
})
