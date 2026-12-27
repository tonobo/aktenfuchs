import { beforeEach, expect, it, vi } from 'vitest'

const reload = vi.fn()
const worker = { postMessage: vi.fn() }
let container: EventTarget & { controller: object | null }

async function start(waiting: object | null) {
  vi.resetModules()
  vi.stubEnv('PROD', true)
  container = Object.assign(new EventTarget(), { controller: {}, register: () => Promise.resolve(Object.assign(new EventTarget(), { waiting, installing: null, update: () => Promise.resolve() })) })
  Object.defineProperty(navigator, 'serviceWorker', { configurable: true, value: container })
  const pwa = await import('./pwa')
  pwa.registerServiceWorker()
  await new Promise((resolve) => setTimeout(resolve))
  return pwa.update
}
beforeEach(() => {
  vi.clearAllMocks()
  vi.spyOn(window.location, 'reload').mockImplementation(reload)
})

it('reloads the tab that accepted the new version', async () => {
  const update = await start(worker)
  update.get()!()
  expect(worker.postMessage).toHaveBeenCalledWith('skip-waiting')
  container.dispatchEvent(new Event('controllerchange'))
  expect(reload).toHaveBeenCalledOnce()
})

it('asks in the other tabs instead of reloading them', async () => {
  const update = await start(null)
  expect(update.get()).toBeNull()
  container.dispatchEvent(new Event('controllerchange'))
  expect(reload).not.toHaveBeenCalled()
  update.get()!()
  expect(reload).toHaveBeenCalledOnce()
})
