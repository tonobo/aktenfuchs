// Screenshots of the running app: node scripts/shots.mjs <base url> <out dir> <path>... [--en] [--full]
// Takes 390 and 1440 px, light and dark. Uses the Chromium that Playwright 1.62 already has; never downloads.
import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { chromium } from '@playwright/test'

const args = process.argv.slice(2)
const flags = new Set(args.filter((a) => a.startsWith('--')))
const [base, out, ...paths] = args.filter((a) => !a.startsWith('--'))
if (!base || !out || paths.length === 0) {
  console.error('usage: node scripts/shots.mjs <base url> <out dir> <path>... [--en] [--full]')
  process.exit(2)
}
await mkdir(out, { recursive: true })
const browser = await chromium.launch()
let failed = false
for (const [name, width, height] of [['phone', 390, 844], ['desk', 1440, 900]]) {
  for (const colorScheme of ['light', 'dark']) {
    const context = await browser.newContext({ viewport: { width, height }, colorScheme, locale: flags.has('--en') ? 'en-GB' : 'de-DE', hasTouch: name === 'phone', isMobile: name === 'phone', reducedMotion: 'reduce' })
    const page = await context.newPage()
    page.on('console', (m) => m.type() === 'error' && console.log(`[${name} ${colorScheme}] ${m.text()}`))
    page.on('pageerror', (e) => {
      failed = true
      console.log(`[${name} ${colorScheme}] ${e.stack}`)
    })
    if (flags.has('--en')) await page.route('**/api/v1/me', async (route) => {
      const res = await route.fetch()
      const me = await res.json()
      if (me.user) me.user.locale = 'en'
      await route.fulfill({ response: res, json: me })
    })
    for (const path of paths) {
      // The event stream never ends, so waiting for an idle network would time out.
      await page.goto(base + path, { waitUntil: 'load' })
      await page.locator('h1, h2').first().waitFor({ timeout: 15000 }).catch(() => console.log(`no heading on ${path}`))
      await page.waitForTimeout(700)
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
      if (overflow > 0) console.log(`[${name}] ${path} is ${overflow}px too wide`)
      const file = `${path.replace(/[^a-z0-9]+/gi, '-').replace(/^-|-$/g, '') || 'home'}-${name}-${colorScheme}.png`
      await page.screenshot({ path: join(out, file), fullPage: flags.has('--full') })
    }
    await context.close()
  }
}
await browser.close()
process.exit(failed ? 1 : 0)
