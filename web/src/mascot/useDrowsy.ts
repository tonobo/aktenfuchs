import { useEffect, useState } from 'react'

const ACTIVITY = ['pointermove', 'pointerdown', 'keydown', 'wheel'] as const

/** True once the user has not touched the page for a while. */
export function useDrowsy(afterMs: number): boolean {
  const [drowsy, setDrowsy] = useState(false)

  useEffect(() => {
    let last = Date.now()
    let timer = setTimeout(check, afterMs)
    // Activity only stores the time; the timer catches up, so a moving pointer costs next to nothing.
    function check() {
      const left = last + afterMs - Date.now()
      if (left <= 0) setDrowsy(true)
      else timer = setTimeout(check, left)
    }
    function wake() {
      const slept = Date.now() - last >= afterMs
      last = Date.now()
      if (!slept) return
      setDrowsy(false)
      clearTimeout(timer)
      timer = setTimeout(check, afterMs)
    }
    ACTIVITY.forEach((type) => window.addEventListener(type, wake, { passive: true }))
    return () => {
      clearTimeout(timer)
      ACTIVITY.forEach((type) => window.removeEventListener(type, wake))
    }
  }, [afterMs])

  return drowsy
}
