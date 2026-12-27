import { test as base, expect, type APIRequestContext, type BrowserContext, type Page } from '@playwright/test'
import { file, readDemo, type Demo, type Person } from './demo.ts'

export { expect } from '@playwright/test'
export type Options = { instance: string }

export type Doc = { id: string; title: string; status: string; pageCount: number; hasEInvoice: boolean; tenantId: string }
type Tenant = { id: string; name: string }

/** What is right although it is an error: files without a picture, a calendar that nobody has asked for. */
const EXPECTED = [/^404 GET .*\/content\/thumbnail$/, /^404 GET .*\/calendar-token$/,
  // Playwright's own script for traces, which the sandbox of rendered mails and invoices keeps out.
  /^console: Blocked script execution in .*\/content\/rendered/]

/** The JSON API as one person, for what a test needs but does not test. */
export class Api {
  readonly #request: APIRequestContext
  constructor(request: APIRequestContext) {
    this.#request = request
  }

  async call<T>(method: string, path: string, data?: unknown): Promise<T> {
    const res = await this.#request.fetch(`/api/v1${path}`, { method, data })
    expect(res.ok(), `${method} ${path}: ${res.status()}`).toBe(true)
    return (res.status() === 204 ? undefined : await res.json()) as T
  }

  async tenant(name: string) {
    const { tenants } = await this.call<{ tenants: Tenant[] }>('GET', '/me')
    return tenants.find((t) => t.name === name)!
  }

  async document(title: string) {
    const { items } = await this.call<{ items: Doc[] }>('GET', '/documents?limit=200')
    return items.find((d) => d.title === title)!
  }

  async upload(name: string, buffer: Buffer, more: Record<string, string> = {}) {
    const tenantId = (await this.tenant('Mara Winterfeld')).id
    const res = await this.#request.post('/api/v1/documents', { multipart: { file: { name, mimeType: 'application/pdf', buffer }, tenantId, ...more } })
    const { items } = (await res.json()) as { items: { documentId: string }[] }
    const id = items[0]!.documentId
    await expect.poll(async () => (await this.call<Doc>('GET', `/documents/${id}`)).status, { timeout: 20_000, intervals: [150] }).toBe('inbox')
    return this.call<Doc>('GET', `/documents/${id}`)
  }

  /** A document in the archive, with a title nobody else uses. */
  async file(title: string, buffer: Buffer, more?: Record<string, string>) {
    const doc = await this.upload(`${title}.pdf`, buffer, more)
    await this.call('PATCH', `/documents/${doc.id}`, { title })
    await this.call('POST', '/documents/bulk', { ids: [doc.id], action: 'file' })
    return { ...doc, title }
  }
}

type Fixtures = Options & {
  demo: Demo
  /** Opens a window of a person. Every window is watched for errors until the test ends. */
  as: (who: Person | null) => Promise<Page>
  /** Allows an error that the test provokes, as "404 GET url". */
  allow: (error: RegExp) => void
  mara: Page
  api: Api
  phone: boolean
}

export const test = base.extend<Fixtures>({
  instance: ['desktop', { option: true }],
  phone: async ({ isMobile }, use) => use(isMobile),
  demo: async ({ instance }, use) => use(readDemo(instance)),
  allow: async ({}, use, info) => use((error) => void info.annotations.push({ type: 'allow', description: error.source })),
  as: async ({ browser, instance, contextOptions, baseURL, locale, timezoneId, viewport, deviceScaleFactor, isMobile, hasTouch }, use, info) => {
    const contexts: BrowserContext[] = []
    const problems: string[] = []
    const watch = (page: Page) => {
      page.on('pageerror', (e) => problems.push(`page error: ${e.stack ?? e.message}`))
      page.on('console', (m) => m.type() === 'error' && !m.text().startsWith('Failed to load resource') && problems.push(`console: ${m.text()}`))
      page.on('response', (r) => r.status() >= 400 && problems.push(`${r.status()} ${r.request().method()} ${r.url()}`))
    }
    await use(async (who) => {
      const context = await browser.newContext({
        ...contextOptions, baseURL, locale, timezoneId, viewport, deviceScaleFactor, isMobile, hasTouch,
        ...(who ? { storageState: file(`${instance}-${who}.json`) } : {}),
      })
      contexts.push(context)
      context.on('page', watch)
      return context.newPage()
    })
    const allowed = [...EXPECTED, ...info.annotations.filter((a) => a.type === 'allow').map((a) => new RegExp(a.description!))]
    if (info.status === info.expectedStatus) expect(problems.filter((p) => !allowed.some((a) => a.test(p))), 'errors in the browser').toEqual([])
    await Promise.all(contexts.map((c) => c.close()))
  },
  mara: async ({ as }, use) => use(await as('mara')),
  api: async ({ playwright, baseURL, instance }, use) => {
    const request = await playwright.request.newContext({ baseURL, storageState: file(`${instance}-mara.json`) })
    await use(new Api(request))
    await request.dispose()
  },
})

/** The phone hides the fields and pages behind the preview; the desktop shows both. */
export async function openPages(page: Page, phone: boolean) {
  if (phone) await page.getByRole('button', { name: /ansehen$/i }).click()
}
