import { expect, test } from '../fixtures.ts'

const PAGES = ['/inbox', '/archive', '/archive?view=grid', '/search?q=Strom', '/chat', '/deadlines', '/stats', '/upload', '/settings',
  ...['profile', 'people', 'sharing', 'channels', 'vocabulary', 'passwords', 'integrations', 'export', 'jobs', 'admin'].map((s) => `/settings/${s}`)]

for (const who of ['mara', 'jannis'] as const) {
  test(`every page opens without an error for ${who}`, async ({ as }) => {
    test.slow()
    const page = await as(who)
    for (const path of PAGES) {
      await page.goto(path)
      await expect(page.getByRole('heading').first(), path).toBeVisible()
      await expect(page.locator('main').getByText('Das hat nicht geklappt'), path).toHaveCount(0)
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${path} is too wide`).toBeLessThanOrEqual(0)
    }
  })
}

test('every kind of document can be looked at', async ({ mara, api, phone }) => {
  test.slow()
  const kinds: [string, RegExp][] = [
    ['Klavierunterricht Lotte', /Musikschule Taktvoll/], // XRechnung
    ['Stromrechnung – Nordlicht Energie GmbH', /Nordlicht Energie/], // ZUGFeRD
    ['Klassenfahrt an den Waldsee', /Waldsee/], // scan
    ['Angebot Keramikkurs für Café Morgenrot', /Abendkurs für acht Personen/], // Office
    ['Rechnung – Fernweh Tickets', /Fernweh/], // mail
  ]
  for (const [title, text] of kinds) {
    const doc = await api.document(title)
    expect(doc, title).toBeTruthy()
    await mara.goto(`/documents/${doc.id}`)
    await expect(mara.getByRole('heading', { name: title })).toBeVisible()
    if (phone) await mara.getByRole('button', { name: /ansehen$/i }).click()
    const tab = mara.getByRole('radio', { name: 'Text', exact: true })
    if (await mara.getByRole('radiogroup', { name: 'Ansicht' }).isVisible()) await tab.click()
    await expect(mara.getByRole('region', { name: 'Text' })).toContainText(text)
  }
})
