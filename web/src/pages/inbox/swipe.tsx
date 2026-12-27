import { CheckIcon, Trash2Icon } from 'lucide-react'
import { useRef, useState, type ReactNode, type TouchEvent } from 'react'
import { cn } from '@/lib/cn'

const DECIDE = 10
const COMMIT = 96

/**
 * Swipe right to file, left to trash. Only for touch, and only as a shortcut: both
 * actions also have buttons. Vertical movement always scrolls the page.
 */
export function Swipe({ onRight, onLeft, children }: { onRight?: () => void; onLeft: () => void; children: ReactNode }) {
  const start = useRef<{ x: number; y: number; axis?: 'x' | 'y' } | null>(null)
  const [dx, setDx] = useState(0)
  const [dragging, setDragging] = useState(false)

  const begin = (e: TouchEvent) => {
    const t = e.touches[0]
    // Fields need horizontal movement for the text cursor; the screen edge belongs to the system's back gesture.
    const blocked = e.touches.length !== 1 || !t || t.clientX < 24 || (e.target instanceof Element && e.target.closest('input, textarea, select, [role="combobox"]'))
    start.current = blocked ? null : { x: t.clientX, y: t.clientY }
  }
  const move = (e: TouchEvent) => {
    const s = start.current
    const t = e.touches[0]
    if (!s || !t) return
    const x = t.clientX - s.x
    const y = t.clientY - s.y
    if (!s.axis) {
      if (Math.max(Math.abs(x), Math.abs(y)) < DECIDE) return
      s.axis = Math.abs(x) > Math.abs(y) * 1.4 ? 'x' : 'y'
      setDragging(s.axis === 'x')
    }
    if (s.axis === 'x') setDx(x > 0 && !onRight ? x / 6 : x)
  }
  const end = () => {
    if (start.current?.axis === 'x') {
      if (dx >= COMMIT) onRight?.()
      else if (dx <= -COMMIT) onLeft()
    }
    start.current = null
    setDragging(false)
    setDx(0)
  }
  const ready = Math.abs(dx) >= COMMIT
  return (
    <div className={cn('relative', dx !== 0 && 'overflow-x-clip')} onTouchStart={begin} onTouchMove={move} onTouchEnd={end} onTouchCancel={() => { start.current = null; setDragging(false); setDx(0) }}>
      {dx !== 0 && (
        <div aria-hidden className={cn('absolute inset-0 flex items-center rounded-md px-6 transition-colors duration-150', dx > 0 ? (ready ? 'bg-spruce text-sheet' : 'bg-spruce-soft text-spruce') : cn('justify-end', ready ? 'bg-danger text-on-danger' : 'bg-danger-soft text-danger'))}>
          {dx > 0 ? <CheckIcon className="size-7" strokeWidth={2.75} /> : <Trash2Icon className="size-6" />}
        </div>
      )}
      <div className={cn('relative touch-pan-y', !dragging && 'transition-transform duration-200 ease-out')} style={dx ? { transform: `translateX(${dx}px)` } : undefined}>{children}</div>
    </div>
  )
}
