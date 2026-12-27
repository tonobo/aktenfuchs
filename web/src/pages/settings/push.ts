import { useCallback, useEffect, useState } from 'react'
import { api, ApiError } from '@/api'
import { useMe } from '@/app/session'
import { isMine } from '@/lib/push'

/**
 * `server`: not set up there. `install`: iPhones allow messages only to an app on the
 * home screen. `blocked`: refused in the browser, and only the browser can undo that.
 */
export type PushState = 'loading' | 'server' | 'unsupported' | 'install' | 'blocked' | 'off' | 'on'

export function base64UrlToBytes(s: string): Uint8Array<ArrayBuffer> {
  const text = atob(s.replace(/-/g, '+').replace(/_/g, '/'))
  return Uint8Array.from(text, (c) => c.charCodeAt(0))
}

const isIos = () => /iPhone|iPad|iPod/.test(navigator.userAgent)
const isInstalled = () => window.matchMedia('(display-mode: standalone)').matches

async function readState(): Promise<PushState> {
  if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) return isIos() && !isInstalled() ? 'install' : 'unsupported'
  if (Notification.permission === 'denied') return 'blocked'
  const registration = await navigator.serviceWorker.getRegistration()
  if (!registration) return 'unsupported'
  const sub = await registration.pushManager.getSubscription()
  return sub && (await isMine(sub)) ? 'on' : 'off'
}

/** Messages on this device. Each device is switched on by itself. */
export function usePush() {
  const { features } = useMe()
  const enabled = features.push && Boolean(features.vapidPublicKey)
  const [found, setFound] = useState<PushState>('loading')

  useEffect(() => {
    let current = true
    void readState().catch((err: unknown): PushState => (err instanceof ApiError ? 'loading' : 'unsupported')).then((s) => current && setFound(s))
    return () => {
      current = false
    }
  }, [])

  const turn = useCallback(async (on: boolean) => {
    const registration = await navigator.serviceWorker.getRegistration()
    if (!registration || !features.vapidPublicKey) return setFound('unsupported')
    const old = await registration.pushManager.getSubscription()
    if (!on) {
      if (old) {
        await api.push.unsubscribe(old.toJSON())
        await old.unsubscribe()
      }
      return setFound('off')
    }
    const permission = await Notification.requestPermission()
    if (permission !== 'granted') return setFound(permission === 'denied' ? 'blocked' : 'off')
    const sub = old ?? (await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: base64UrlToBytes(features.vapidPublicKey) }))
    try {
      await api.push.subscribe(sub.toJSON())
    } catch (err) {
      // Without the server's knowledge the subscription would look switched on and stay silent.
      await sub.unsubscribe()
      throw err
    }
    setFound('on')
  }, [features.vapidPublicKey])

  return { state: enabled ? found : ('server' as const), turn }
}
