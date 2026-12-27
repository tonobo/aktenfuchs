import { defineConfig } from '@playwright/test'
import type { Options } from './fixtures.ts'

/** Each project has a demo of its own, so their tests cannot disturb each other. */
export const instances = [
  { name: 'desktop', port: 18091, use: { viewport: { width: 1440, height: 900 } } },
  // Chromium with the size and touch of a phone, so that one browser is enough.
  { name: 'phone', port: 18092, use: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true } },
] as const

export default defineConfig<Options>({
  testDir: 'tests',
  globalSetup: './setup.ts',
  outputDir: 'test-results',
  // Tests make their own documents and never count on the state of others.
  fullyParallel: true,
  workers: 3,
  // Chromium itself crashes now and then on a busy machine. A test that needs this is reported as flaky.
  retries: process.env.CI ? 1 : 0,
  forbidOnly: Boolean(process.env.CI),
  timeout: 30_000,
  expect: { timeout: 10_000 },
  reporter: process.env.CI ? [['github'], ['list'], ['html', { open: 'never' }]] : [['list']],
  use: {
    browserName: 'chromium',
    locale: 'de-DE',
    timezoneId: 'Europe/Berlin',
    contextOptions: { reducedMotion: 'reduce' },
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: instances.map(({ name, port, use }) => ({ name, use: { ...use, baseURL: `http://localhost:${port}`, instance: name } })),
})
