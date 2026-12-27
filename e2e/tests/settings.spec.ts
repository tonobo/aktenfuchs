import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, test } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('a group is made, and an invited person joins', async ({ mara: page, as }) => {
  const name = `Lesekreis ${word()}`
  await page.goto('/settings/people')
  await page.getByRole('button', { name: 'Hinzufügen' }).or(page.getByRole('link', { name: 'Hinzufügen' })).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByText('Gruppe', { exact: true }).click()
  await dialog.getByLabel('Name').fill(name)
  await dialog.getByRole('button', { name: 'Anlegen' }).click()
  await expect(page.getByText(`${name} ist angelegt`)).toBeVisible()
  if (await page.getByRole('heading', { name }).count() === 0) await page.getByRole('link', { name: new RegExp(name) }).click()
  await page.getByRole('button', { name: 'Einladen' }).click()
  const invite = page.getByRole('dialog', { name: `In ${name} einladen` })
  await invite.getByRole('combobox', { name: 'Wen?' }).click()
  await page.getByRole('option', { name: 'Jannis Winterfeld' }).click()
  await invite.getByRole('button', { name: 'Einladen' }).click()
  await expect(page.getByText('Jannis Winterfeld ist eingeladen')).toBeVisible()

  const jannis = await as('jannis')
  await jannis.goto('/settings/people')
  await jannis.getByRole('listitem').filter({ hasText: name }).getByRole('button', { name: 'Beitreten' }).click()
  await expect(jannis.getByText(`Du bist jetzt bei ${name} dabei`)).toBeVisible()
  await expect(page.getByText('Eingeladen', { exact: true })).toHaveCount(0)
})

test('tags are made, renamed and merged', async ({ mara: page, api }) => {
  const [one, two] = [`Kfz ${word()}`, `Auto ${word()}`]
  const tenantId = (await api.tenant('Mara Winterfeld')).id
  await api.call('POST', '/tags', { tenantId, name: two })
  await page.goto('/settings/vocabulary')
  await page.getByRole('button', { name: 'Neues Tag' }).click()
  await page.getByRole('dialog').getByLabel('Name').fill(one)
  await page.getByRole('dialog').getByRole('button', { name: /Anlegen|Speichern/ }).click()
  await page.getByPlaceholder('Tag suchen').fill(one)
  await page.getByRole('button', { name: new RegExp(one) }).or(page.getByRole('link', { name: new RegExp(one) })).first().click()
  const sheet = page.getByRole('dialog')
  await sheet.getByRole('combobox', { name: /zusammenführen/ }).fill(two)
  await page.getByRole('option', { name: two }).click()
  await sheet.getByRole('button', { name: 'Zusammenführen' }).click()
  await page.getByRole('alertdialog').or(page.getByRole('dialog').last()).getByRole('button', { name: 'Zusammenführen' }).click()
  await expect.poll(async () => (await api.call<{ items: { name: string }[] }>('GET', `/tags?tenant=${tenantId}`)).items.filter((t) => t.name === one || t.name === two).length).toBe(1)
})

test('an assistant gets a key, and may read but only what is allowed', async ({ mara: page, playwright, demo }) => {
  const name = `Assistent ${word()}`
  await page.goto('/settings/integrations')
  await page.getByText('Für Fortgeschrittene: Zugang mit Schlüssel').click()
  await page.getByRole('button', { name: 'Neuer Zugang' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Wofür?').fill(name)
  await dialog.getByRole('button', { name: 'Anlegen' }).click()
  const key = page.getByRole('dialog').getByRole('textbox', { name: 'Schlüssel' })
  const token = (await key.count()) ? await key.inputValue() : await page.getByRole('dialog').getByText(/^af_/).innerText()
  await page.getByRole('button', { name: 'Ich habe es kopiert' }).click()

  const mcp = await playwright.request.newContext({ extraHTTPHeaders: { Authorization: `Bearer ${token}`, Accept: 'application/json, text/event-stream' } })
  const call = async (method: string, params: unknown) => (await mcp.post(`${demo.url}/mcp`, { data: { jsonrpc: '2.0', id: 1, method, params } })).text()
  const search = (query: string) => call('tools/call', { name: 'search_documents', arguments: { query } })
  expect(await search('Kraftwerk Nord')).toContain('Vertrag Fitnessstudio')
  expect(await search('Quittengelee')).not.toContain('Laborbefund')
  await mcp.dispose()

  await page.getByRole('button', { name: `Zugang „${name}“ sperren` }).click()
  await page.getByRole('alertdialog').or(page.getByRole('dialog')).getByRole('button', { name: /sperren|Entfernen|Löschen/i }).click()
  await expect(page.getByText(`Der Zugang „${name}“ ist gesperrt`)).toBeVisible()
  expect((await page.request.post('/mcp', { headers: { Authorization: `Bearer ${token}` }, data: { jsonrpc: '2.0', id: 1, method: 'tools/list' } })).status()).toBe(401)
})

test('the calendar address serves the deadlines', async ({ as, playwright }) => {
  const page = await as('jannis')
  await page.goto('/settings/integrations')
  const create = page.getByRole('button', { name: 'Kalenderadresse anlegen' })
  await create.click()
  const field = page.getByRole('textbox', { name: 'Kalenderadresse' }).or(page.getByText(/\/calendar\/.*\.ics/)).first()
  await expect(field).toBeVisible()
  const url = (await field.evaluate((e) => (e instanceof HTMLInputElement ? e.value : e.textContent))) ?? ''
  const anybody = await playwright.request.newContext()
  const feed = await (await anybody.get(url)).text()
  expect(feed).toContain('BEGIN:VCALENDAR')
  expect(feed).toContain('Reparatur Thermostatventil')
  await anybody.dispose()
})

test('a locked PDF is opened with its password', async ({ mara: page, api, allow }) => {
  const dir = mkdtempSync(join(tmpdir(), 'aktenfuchs-e2e-'))
  const company = `${word()} Sparkasse`
  try {
    writeFileSync(join(dir, 'a.pdf'), pdf(invoice(company)))
    execFileSync('qpdf', ['--encrypt', '--user-password=lindenblatt', '--owner-password=x', '--bits=256', '--', join(dir, 'a.pdf'), join(dir, 'b.pdf')])
    const tenantId = (await api.tenant('Mara Winterfeld')).id
    const locked = readFileSync(join(dir, 'b.pdf'))
    const res = await page.request.post('/api/v1/documents', { multipart: { file: { name: 'auszug.pdf', mimeType: 'application/pdf', buffer: locked }, tenantId } })
    const { items } = (await res.json()) as { items: { documentId: string }[] }
    const at = `/documents/${items[0]!.documentId}`
    await page.goto(at)
    await expect(page.getByText('Die Datei ist mit einem Passwort geschützt')).toBeVisible()
    allow(/^422 POST .*\/unlock$/)
    await page.getByLabel('Passwort der Datei').fill('falsch')
    await page.getByRole('button', { name: 'Öffnen', exact: true }).click()
    await expect(page.getByText('Das Passwort passt nicht.')).toBeVisible()
    await page.getByLabel('Passwort der Datei').fill('lindenblatt')
    await page.getByRole('button', { name: 'Öffnen', exact: true }).click()
    await expect(page.getByRole('heading', { level: 1 })).toContainText(company, { timeout: 20_000 })

    await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
    await expect(page.getByRole('menuitem').first()).toHaveText('Version von aktenfuchs (ohne Passwort)')
    const take = async (name: string) => {
      const [file] = await Promise.all([page.waitForEvent('download'), page.getByRole('menuitem', { name }).click()])
      return readFileSync(await file.path())
    }
    expect((await take('Version von aktenfuchs (ohne Passwort)')).includes('/Encrypt')).toBe(false)
    await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
    expect((await take('Original (mit Passwort)')).equals(locked)).toBe(true)
  } finally {
    rmSync(dir, { recursive: true })
  }
})

test('documents are merged', async ({ mara: page, api }) => {
  const [a, b] = [`Teil eins ${word()}`, `Teil zwei ${word()}`]
  const doc = await api.file(a, pdf(invoice(a)))
  await api.file(b, pdf(invoice(b)))
  await page.goto(`/documents/${doc.id}`)
  await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Mit anderen zusammenfügen' }).click()
  const dialog = page.getByRole('dialog', { name: 'Dokumente zusammenfügen' })
  await dialog.getByRole('combobox').or(dialog.getByRole('searchbox')).or(dialog.getByRole('textbox')).first().fill(b)
  await page.getByRole('option', { name: new RegExp(b) }).or(dialog.getByRole('button', { name: new RegExp(`^(?!„).*${b}`) })).first().click()
  await dialog.getByRole('button', { name: '2 Dokumente zusammenfügen' }).click()
  await expect(page.getByText('Zusammengefügt').first()).toBeVisible()
})

test('a reason is given when documents cannot be merged', async ({ mara: page, api, allow }) => {
  allow(/^422 POST .*\/merge$/)
  const title = `Quittung ${word()}`
  const doc = await api.file(title, pdf(invoice(title)))
  await page.goto(`/documents/${doc.id}`)
  await page.getByRole('main').getByRole('button', { name: 'Mehr', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Mit anderen zusammenfügen' }).click()
  const dialog = page.getByRole('dialog', { name: 'Dokumente zusammenfügen' })
  // An invoice that is only XML, and belongs to somebody else.
  await dialog.getByRole('combobox').or(dialog.getByRole('searchbox')).or(dialog.getByRole('textbox')).first().fill('Klavierunterricht Lotte')
  await page.getByRole('option', { name: /Klavierunterricht Lotte/ }).or(dialog.getByRole('button', { name: /^(?!„).*Klavierunterricht Lotte/ })).first().click()
  await dialog.getByRole('button', { name: '2 Dokumente zusammenfügen' }).click()
  await expect(page.getByText(/kein PDF|desselben Besitzers/)).toBeVisible()
})
