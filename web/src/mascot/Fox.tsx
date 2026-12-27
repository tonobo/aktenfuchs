import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import { isPageHidden, prefersReducedMotion, subscribePageHidden, subscribePointer, subscribeReducedMotion } from './environment'
import { FoxArt } from './FoxArt'
import { FoxMark } from './FoxMark'
import { changeState } from './motion'
import type { FoxLook, FoxState } from './types'
import './fox.css'

const SMALLEST_FULL_FIGURE = 40
// Roomy enough for the hop, the sign and every swing of the tail: nothing is ever drawn outside.
const FIGURE_BOX = '-18 -36 352 352'
const MARK_BOX = '-110 -124 220 220'
const POINTER_REACH = 640

export interface FoxProps {
  /** `catch` and `joy` play once per change; go through another state to play them again. */
  state?: FoxState
  look?: FoxLook
  /** Edge length in px. Below 40 px only the simplified head is drawn. */
  size?: number
  variant?: 'full' | 'mark'
  className?: string
}

const clamp = (value: number) => Math.max(-1, Math.min(1, value))

/** The fox. Purely decorative: whatever its state means must also be said in text next to it. */
export function Fox({ state = 'idle', look = 'pointer', size = 96, variant, className = '' }: FoxProps) {
  const svg = useRef<SVGSVGElement>(null)
  const running = useRef<Animation[]>([])
  // React only renders the first state; later ones are set by changeState, which measures before and after.
  const [firstState] = useState(state)
  const uid = `fox${useId().replace(/[^a-zA-Z0-9]/g, '')}`
  const still = useSyncExternalStore(subscribeReducedMotion, prefersReducedMotion, () => true)
  const hidden = useSyncExternalStore(subscribePageHidden, isPageHidden, () => false)
  const mark = (variant ?? (size < SMALLEST_FULL_FIGURE ? 'mark' : 'full')) === 'mark'
  const followsPointer = look === 'pointer' && !still && !hidden
  const lookX = typeof look === 'object' ? clamp(look.x) : 0
  const lookY = typeof look === 'object' ? clamp(look.y) : 0

  useLayoutEffect(() => {
    if (svg.current) running.current = changeState(svg.current, state, running.current, !still && !hidden)
  }, [state, still, hidden])

  useEffect(() => {
    const element = svg.current
    if (!element) return
    const turn = (x: number, y: number) => {
      element.style.setProperty('--fox-look-x', x.toFixed(3))
      element.style.setProperty('--fox-look-y', y.toFixed(3))
    }
    turn(lookX, lookY)
    if (!followsPointer) return
    return subscribePointer((x, y) => {
      const box = element.getBoundingClientRect()
      const dx = x - (box.left + box.width / 2)
      const dy = y - (box.top + box.height * 0.4)
      if (Math.hypot(dx, dy) > POINTER_REACH) turn(0, 0)
      else turn(clamp(dx / 220), clamp(dy / 220))
    })
  }, [followsPointer, lookX, lookY])

  return (
    <svg
      ref={svg}
      className={`fox ${mark ? 'fox-mark' : 'fox-full'} ${className}`.trim()}
      data-state={firstState}
      data-paused={hidden || undefined}
      viewBox={mark ? MARK_BOX : FIGURE_BOX}
      width={size}
      height={size}
      aria-hidden="true"
      focusable="false"
    >
      {mark ? <FoxMark uid={uid} /> : <FoxArt uid={uid} />}
    </svg>
  )
}
