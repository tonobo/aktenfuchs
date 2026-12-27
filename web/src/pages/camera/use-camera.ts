import { useCallback, useEffect, useRef, useState } from 'react'

export type CameraState = 'starting' | 'on' | 'denied' | 'none'
type Torch = { torch?: boolean }

/** Runs the rear camera while the component is on screen, `enabled` and the tab is visible. */
export function useCamera(enabled: boolean) {
  const video = useRef<HTMLVideoElement>(null)
  const track = useRef<MediaStreamTrack | null>(null)
  const [state, setState] = useState<CameraState>('starting')
  const [torch, setTorch] = useState<boolean | null>(null)
  const [visible, setVisible] = useState(!document.hidden)
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const change = () => setVisible(!document.hidden)
    document.addEventListener('visibilitychange', change)
    return () => document.removeEventListener('visibilitychange', change)
  }, [])

  useEffect(() => {
    if (!enabled || !visible) return
    let gone = false
    let stream: MediaStream | undefined
    const start = async () => {
      // Missing without https, and in some built-in browsers of other apps.
      const devices = navigator.mediaDevices as MediaDevices | undefined
      if (!devices?.getUserMedia) return setState('none')
      setState('starting')
      try {
        stream = await devices.getUserMedia({ audio: false, video: { facingMode: { ideal: 'environment' }, width: { ideal: 3840 }, height: { ideal: 2160 } } })
        const el = video.current
        if (gone || !el) return stream.getTracks().forEach((t) => t.stop())
        const [first] = stream.getVideoTracks()
        track.current = first
        // Unplugged, or taken over by a phone call.
        first.onended = () => !gone && setState('none')
        setTorch((first.getCapabilities?.() as Torch | undefined)?.torch ? false : null)
        el.srcObject = stream
        await el.play()
        if (!gone) setState('on')
      } catch (err) {
        if (!gone) setState(err instanceof DOMException && err.name === 'NotAllowedError' ? 'denied' : 'none')
      }
    }
    void start()
    return () => {
      gone = true
      track.current = null
      stream?.getTracks().forEach((t) => t.stop())
    }
  }, [enabled, visible, attempt])

  const toggleTorch = useCallback(async () => {
    const next = !torch
    try {
      await track.current?.applyConstraints({ advanced: [{ torch: next } as MediaTrackConstraintSet] })
      setTorch(next)
    } catch {
      setTorch(null)
    }
  }, [torch])

  return { video, state, torch, toggleTorch, retry: () => setAttempt((n) => n + 1) }
}
