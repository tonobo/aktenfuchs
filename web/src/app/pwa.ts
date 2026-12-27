import { createStore } from '@/lib/store'

/** Set while a newer version waits. Calling it reloads this tab with it. */
export const update = createStore<(() => void) | null>(null)

/** Registers the service worker and asks before a new version replaces the running one. */
export function registerServiceWorker() {
  if (!import.meta.env.PROD || !('serviceWorker' in navigator)) return
  const { serviceWorker } = navigator
  // Without a controller this is the first visit: nothing to reload for.
  const hadController = serviceWorker.controller !== null
  let accepted = false
  serviceWorker.addEventListener('controllerchange', () => {
    if (!hadController) return
    if (accepted) return location.reload()
    // Accepted in another tab. This one may hold unsent work, so it asks for itself.
    update.set(() => location.reload())
  })
  const offer = (worker: ServiceWorker) =>
    update.set(() => {
      accepted = true
      worker.postMessage('skip-waiting')
    })
  void serviceWorker
    .register('/sw.js')
    .then((reg) => {
      if (reg.waiting && hadController) offer(reg.waiting)
      reg.addEventListener('updatefound', () => {
        const worker = reg.installing
        worker?.addEventListener('statechange', () => {
          if (worker.state === 'installed' && hadController) offer(worker)
        })
      })
      // Installed apps stay open for days.
      setInterval(() => void reg.update().catch(() => undefined), 3_600_000)
    })
    .catch(() => undefined)
}
