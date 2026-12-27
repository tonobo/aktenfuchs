import { expect, test } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('a document is shared with a person, who sees it at once and loses it at once', async ({ mara, as, api, allow }) => {
  allow(/^404 GET .*\/documents\/|^console: ApiError: Not found/)
  const title = `Zaunrechnung ${word()}`
  const doc = await api.file(title, pdf(invoice(title)))
  const jannis = await as('jannis')
  await jannis.goto('/archive')
  await expect(jannis.getByRole('heading', { name: 'Archiv', exact: true })).toBeVisible()
  await expect(jannis.getByText(title)).toHaveCount(0)

  await mara.goto(`/documents/${doc.id}`)
  await mara.getByRole('banner').or(mara.locator('main')).getByRole('button', { name: 'Teilen', exact: true }).first().click()
  const dialog = mara.getByRole('dialog', { name: 'Dokument teilen' })
  await dialog.getByText('Jannis Winterfeld', { exact: true }).click()
  await expect(dialog.getByText('Jannis Winterfeld sieht dann dieses Dokument.')).toBeVisible()
  await dialog.getByRole('button', { name: 'Mit Jannis Winterfeld teilen' }).click()
  await expect(mara.getByText('Mit Jannis Winterfeld geteilt').first()).toBeVisible()

  // Without a reload.
  await expect(jannis.getByText(title).first()).toBeVisible()
  await jannis.getByText(title).first().click()
  await expect(jannis.getByText('Mara Winterfeld teilt dieses Dokument mit dir zum Lesen.')).toBeVisible()
  await expect(jannis.getByLabel('Titel')).toHaveCount(0)

  await mara.locator('main').getByRole('button', { name: 'Teilen', exact: true }).first().click()
  await dialog.getByRole('button', { name: 'Beenden' }).click()
  await expect(jannis.getByRole('heading', { name: 'Hier liegt nichts' })).toBeVisible()
  expect((await jannis.request.get(`/api/v1/documents/${doc.id}`)).status()).toBe(404)
  expect((await jannis.request.get(`/api/v1/documents/${doc.id}/content/original`)).status()).toBe(404)
  await jannis.goto('/archive')
  await expect(jannis.getByRole('heading', { name: 'Archiv', exact: true })).toBeVisible()
  await expect(jannis.getByText(title)).toHaveCount(0)
})

test('a tag shares with the group, and everybody has their own tags', async ({ mara, as, api, instance }) => {
  const title = `Dachrinne ${word()}`
  const doc = await api.file(title, pdf(invoice(title)))
  await mara.goto(`/documents/${doc.id}`)
  await mara.getByRole('combobox', { name: 'Tags' }).fill('Haushalt')
  await mara.getByRole('option', { name: 'Haushalt', exact: true }).click()
  await expect(mara.getByText(/Geteilt mit Eltern/).first()).toBeVisible()

  const jannis = await as('jannis')
  await jannis.goto(`/documents/${doc.id}`)
  await expect(jannis.getByRole('heading', { name: title })).toBeVisible()
  const own = `Meins ${instance} ${word()}`
  await jannis.getByRole('combobox', { name: 'Tags' }).fill(own)
  await jannis.getByRole('option', { name: /anlegen/ }).click()
  await expect(jannis.locator('main').getByText(own, { exact: true })).toBeVisible()
  await jannis.reload()
  await expect(jannis.locator('main').getByText(own, { exact: true })).toBeVisible()

  await mara.reload()
  await expect(mara.getByRole('heading', { name: title })).toBeVisible()
  await expect(mara.getByText(own, { exact: true })).toHaveCount(0)
  expect(JSON.stringify(await api.call('GET', `/documents/${doc.id}`))).not.toContain(own)
})

test('both parents see the documents of their child', async ({ as }) => {
  for (const who of ['mara', 'jannis'] as const) {
    const page = await as(who)
    await page.goto('/search?q=Zeugnis')
    await page.getByRole('link', { name: 'Zeugnis Klasse 3, Lotte' }).click()
    await expect(page.getByRole('heading', { name: 'Zeugnis Klasse 3, Lotte' })).toBeVisible()
    await expect(page.getByLabel('Titel')).toBeVisible()
  }
})

test('a handover changes the owner once it is accepted', async ({ mara, as, api, allow }) => {
  allow(/^404 GET .*\/documents\/|^console: ApiError: Not found/) // the open page of the document asks once more after it is gone
  const title = `Fahrradpass ${word()}`
  const doc = await api.file(title, pdf(invoice(title)))
  await mara.goto(`/documents/${doc.id}`)
  await mara.locator('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await mara.getByRole('menuitem', { name: 'Besitzer ändern' }).click()
  const dialog = mara.getByRole('dialog')
  await dialog.getByText('Jannis Winterfeld', { exact: true }).click()
  await dialog.getByRole('button', { name: 'Jannis Winterfeld anbieten' }).click()
  await expect(mara.getByText('Jannis Winterfeld angeboten').first()).toBeVisible()

  const jannis = await as('jannis')
  await jannis.goto('/inbox')
  const offer = jannis.getByRole('listitem').filter({ hasText: title })
  await offer.getByRole('button', { name: 'Annehmen' }).click()
  await expect(jannis.getByText(`„${title}“ gehört jetzt dir`)).toBeVisible()
  await expect.poll(async () => (await mara.request.get(`/api/v1/documents/${doc.id}`)).status()).toBe(404)
})
