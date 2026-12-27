type Listener = () => void
type PointerListener = (x: number, y: number) => void

const reducedMotionQuery = '(prefers-reduced-motion: reduce)'
const pointerListeners = new Set<PointerListener>()
let frame = 0
let lastX = 0
let lastY = 0

export function prefersReducedMotion(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(reducedMotionQuery).matches
}

export function subscribeReducedMotion(listener: Listener): Listener {
  if (typeof window.matchMedia !== 'function') return () => undefined
  const query = window.matchMedia(reducedMotionQuery)
  query.addEventListener('change', listener)
  return () => query.removeEventListener('change', listener)
}

export function isPageHidden(): boolean {
  return typeof document !== 'undefined' && document.hidden
}

export function subscribePageHidden(listener: Listener): Listener {
  document.addEventListener('visibilitychange', listener)
  return () => document.removeEventListener('visibilitychange', listener)
}

function onPointerMove(event: PointerEvent) {
  if (event.pointerType === 'touch') return
  lastX = event.clientX
  lastY = event.clientY
  frame ||= requestAnimationFrame(() => {
    frame = 0
    pointerListeners.forEach((listener) => listener(lastX, lastY))
  })
}

/** One window listener for all foxes, at most one call per frame. */
export function subscribePointer(listener: PointerListener): Listener {
  if (pointerListeners.size === 0) window.addEventListener('pointermove', onPointerMove, { passive: true })
  pointerListeners.add(listener)
  return () => {
    pointerListeners.delete(listener)
    if (pointerListeners.size > 0) return
    window.removeEventListener('pointermove', onPointerMove)
    cancelAnimationFrame(frame)
    frame = 0
  }
}
