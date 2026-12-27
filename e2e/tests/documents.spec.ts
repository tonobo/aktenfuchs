import { expect, openPages, test, type Doc } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('a document is uploaded, read, looked at, filed and found', async ({ mara: page, phone, api }) => {
  const secret = word()
  const company = `${word()} Gartenbau GmbH`
  await page.goto('/upload')
  await page.locator('input[type=file]').setInputFiles({ name: 'scan.pdf', mimeType: 'application/pdf', buffer: pdf(invoice(company), [`Der Zaun bekommt die Farbe ${secret}.`]) })
  await page.getByRole('button', { name: 'Hochladen', exact: true }).and(page.locator('main button')).click()

  // The row follows the document by itself.
  const row = page.getByRole('listitem').filter({ hasText: company })
  await expect(row).toContainText('Im Eingang')
  await row.getByRole('link').click()
  await expect(page.getByRole('heading', { level: 1 })).toContainText(company)
  const title = await page.getByRole('heading', { level: 1 }).innerText()
  await expect(page.locator('main')).toContainText('119,00 €')

  await openPages(page, phone)
  await expect(page.getByRole('group', { name: 'Seite 1' }).locator('canvas')).toBeVisible()
  await page.getByRole('radio', { name: 'Text' }).click()
  await expect(page.getByRole('region', { name: 'Text' })).toContainText(secret)
  if (phone) await page.getByRole('button', { name: 'Schließen' }).click()

  await page.goto('/inbox')
  const card = page.getByRole('listitem').filter({ hasText: title }).or(page.getByRole('listitem').filter({ has: page.locator(`input[value="${title}"], textarea:text("${title}")`) }))
  await expect(card.first()).toBeVisible()
  await card.first().getByRole('button', { name: /^Passt/ }).click()
  await expect(card).toHaveCount(0)
  await page.goto('/archive')
  const filed = page.locator('main').getByRole('link').filter({ hasText: title })
  await expect(filed.first()).toBeVisible()
  const doc = await api.document(title)
  await expect.poll(async () => (await api.call<Doc>('GET', `/documents/${doc.id}`)).status).toBe('filed')
  await expect(page.locator(`img[src*="${doc.id}/content/thumbnail"]`).first()).toHaveJSProperty('complete', true)
  expect(await page.locator(`img[src*="${doc.id}/content/thumbnail"]`).first().evaluate((i: HTMLImageElement) => i.naturalWidth)).toBeGreaterThan(100)

  // Search leads to the page with the word, and marks it there.
  await page.goto('/search')
  await page.getByRole('searchbox', { name: 'Suche' }).fill(secret)
  const hit = page.getByRole('listitem').filter({ hasText: title })
  await expect(hit).toContainText('Seite 2')
  await hit.locator('mark').first().click()
  await expect(page).toHaveURL(/page=2/)
  await expect(page.locator('mark[data-current]').first()).toBeInViewport()
  await expect(page.locator('mark[data-current]').first()).toHaveText(new RegExp(secret, 'i'))
})

test('the same file twice is one document', async ({ mara: page, api }) => {
  const file = pdf(invoice(`${word()} Glaserei`))
  const doc = await api.upload('fenster.pdf', file)
  await page.goto('/upload')
  await page.locator('input[type=file]').setInputFiles({ name: 'noch-einmal.pdf', mimeType: 'application/pdf', buffer: file })
  await page.locator('main').getByRole('button', { name: 'Hochladen', exact: true }).click()
  const row = page.getByRole('listitem').filter({ hasText: 'Gibt es schon' })
  await expect(row.getByRole('link')).toHaveAttribute('href', `/documents/${doc.id}`)
})

test('a document is split and its page is turned', async ({ mara: page, api }) => {
  const title = `Doppelbogen ${word()}`
  const doc = await api.file(title, pdf(invoice(title), ['Seite zwei gehört nicht dazu.']))
  await page.goto(`/documents/${doc.id}`)
  await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Seiten drehen oder löschen' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByRole('button', { name: 'Seite 1 drehen' }).click()
  await dialog.getByRole('button', { name: 'Speichern' }).click()
  await expect(page.getByText('Seiten geändert').first()).toBeVisible()
  await expect.poll(async () => (await api.call<Doc>('GET', `/documents/${doc.id}`)).status).not.toBe('processing')

  await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Aufteilen' }).click()
  await dialog.getByRole('button', { name: 'Nach Seite 1 trennen' }).click()
  await dialog.getByRole('button', { name: 'In 2 Dokumente aufteilen' }).click()
  await expect(page.getByRole('dialog', { name: '2 neue Dokumente' })).toBeVisible()
})

test('corrections stay, and the trash gives back', async ({ mara: page, api }) => {
  const doc = await api.upload('irgendwas.pdf', pdf(invoice(`${word()} Holz`)))
  const title = `Brennholz ${word()}`
  await page.goto(`/documents/${doc.id}`)
  await page.getByLabel('Titel').fill(title)
  await page.getByLabel('Titel').blur()
  await expect(page.getByRole('heading', { level: 1, name: title })).toBeVisible()
  await page.getByRole('combobox', { name: 'Tags' }).fill(`Garten ${title}`)
  await page.getByRole('option', { name: /anlegen/ }).click()
  await expect.poll(async () => (await api.call<{ tags: unknown[] }>('GET', `/documents/${doc.id}`)).tags.length).toBe(1)
  await page.reload()
  await expect(page.getByLabel('Titel')).toHaveValue(title)

  await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await page.getByRole('menuitem', { name: 'In den Papierkorb' }).click()
  await expect(page.getByText('In den Papierkorb gelegt')).toBeVisible()
  await page.goto(`/documents/${doc.id}`)
  await page.getByRole('button', { name: 'Wiederherstellen' }).click()
  await expect(page.getByText('Dieses Dokument liegt im Papierkorb')).toHaveCount(0)
})
