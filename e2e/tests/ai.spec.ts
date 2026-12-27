import { expect, openPages, test, type Doc } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('the chat answers and its source opens the right page', async ({ mara: page }) => {
  await page.goto('/chat')
  await page.getByRole('textbox', { name: /Frag/ }).fill('Wie lang ist die Kündigungsfrist im Kraftwerk Nord?')
  await page.getByRole('button', { name: 'Senden' }).click()
  const source = page.getByRole('list', { name: 'Quellen' }).last().getByRole('link', { name: /Kraftwerk Nord/ })
  await expect(source).toContainText('S. 2', { timeout: 20_000 })
  await expect(page.locator('main')).toContainText('1 Monat zum Ende der Laufzeit')
  await source.click()
  await expect(page).toHaveURL(/\/documents\/.*page=2/)
  await expect(page.getByRole('group', { name: 'Seite 2' }).locator('canvas')).toBeInViewport()
})

test('a document without AI never reaches the provider', async ({ mara: page, api, demo, phone }) => {
  const sent = async () => (await fetch(`${demo.ai}/_fake/requests`)).text()
  const [hidden, open] = [word(), word()]
  // Through the page, because its switch is what people rely on.
  await page.goto('/upload')
  await page.locator('input[type=file]').setInputFiles({ name: `${hidden}.pdf`, mimeType: 'application/pdf', buffer: pdf(invoice(`${hidden} Praxis`)) })
  await page.getByRole('switch', { name: 'Ohne KI' }).click()
  await page.locator('main').getByRole('button', { name: 'Hochladen', exact: true }).click()
  // For a moment the file is in the choice and in the queue.
  await expect(page.getByRole('switch', { name: 'Ohne KI' })).toHaveCount(0)
  const row = page.getByRole('listitem').filter({ hasText: hidden })
  await expect(row).toContainText('Im Eingang')
  const id = (await row.getByRole('link').getAttribute('href'))!.split('/').pop()!
  const confidential = await api.call<Doc & { aiPolicy: string }>('GET', `/documents/${id}`)
  expect(confidential.aiPolicy).toBe('none')
  // The control: this one is sent, so the log really shows what leaves the server.
  await api.upload('normal.pdf', pdf(invoice(`${open} Praxis`)))
  await expect.poll(sent).toContain(open)

  await page.goto(`/documents/${confidential.id}`)
  await expect(page.getByText('Ohne KI').first()).toBeVisible()
  await expect(page.getByRole('link', { name: 'Dokument fragen' })).toHaveCount(0)
  await openPages(page, phone)
  await page.getByRole('radio', { name: 'Text' }).click()
  await expect(page.getByRole('region', { name: 'Text' })).toContainText(hidden)

  // Search still finds it, on the server alone.
  await page.goto('/search?q=Gartentor')
  await expect(page.getByRole('heading', { name: 'Suche' })).toBeVisible()
  await api.call('POST', `/documents/${confidential.id}/reprocess`)
  await expect.poll(async () => (await api.call<Doc>('GET', `/documents/${confidential.id}`)).status).not.toBe('processing')
  const found = await api.call<{ items: { document: Doc }[] }>('GET', '/search?q=Gartentor&limit=50')
  expect(found.items.map((i) => i.document.id)).toContain(confidential.id)
  await page.goto('/chat')
  await page.getByRole('textbox', { name: /Frag/ }).fill('Was hat die Praxis berechnet?')
  await page.getByRole('button', { name: 'Senden' }).click()
  await expect(page.getByText(/ohne KI fehl/).or(page.getByRole('button', { name: 'Antwort kopieren' })).first()).toBeVisible({ timeout: 20_000 })
  expect(await sent()).not.toContain(hidden)
})
