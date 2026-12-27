import { useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import type { Shot } from './pictures'
import { isConvex, type Point, type Quad } from './scan/raster'

const NAMES = ['topLeft', 'topRight', 'bottomRight', 'bottomLeft'] as const
const ZOOM = 2.5

/** The photo with four corners to drag. While dragging, a magnifier shows what the finger hides. */
export function Corners({ photo, quad, onChange }: { photo: Shot; quad: Quad; onChange: (quad: Quad) => void }) {
  const { t } = useTranslation('camera')
  const box = useRef<HTMLDivElement>(null)
  const grip = useRef<Point>({ x: 0, y: 0 })
  const [dragging, setDragging] = useState<number | null>(null)
  const [width, setWidth] = useState(0)
  const { width: w, height: h } = photo

  const move = (i: number, p: Point) => {
    const next: Quad = [...quad]
    next[i] = { x: Math.max(0, Math.min(w, p.x)), y: Math.max(0, Math.min(h, p.y)) }
    if (isConvex(next, w * h * 0.002)) onChange(next)
  }
  const at = (e: PointerEvent): Point => {
    const r = box.current!.getBoundingClientRect()
    return { x: ((e.clientX - r.left) / r.width) * w, y: ((e.clientY - r.top) / r.height) * h }
  }
  const down = (e: PointerEvent, i: number) => {
    e.currentTarget.setPointerCapture(e.pointerId)
    const p = at(e)
    // Keep the distance between finger and corner, so the corner does not jump.
    grip.current = { x: quad[i].x - p.x, y: quad[i].y - p.y }
    setWidth(box.current!.getBoundingClientRect().width)
    setDragging(i)
  }
  const key = (e: KeyboardEvent, i: number) => {
    const step = (Math.max(w, h) * (e.shiftKey ? 2 : 0.3)) / 100
    const by = { ArrowLeft: [-step, 0], ArrowRight: [step, 0], ArrowUp: [0, -step], ArrowDown: [0, step] }[e.key]
    if (!by) return
    e.preventDefault()
    move(i, { x: quad[i].x + by[0], y: quad[i].y + by[1] })
  }
  const held = dragging === null ? null : quad[dragging]
  const scale = (width / w) * ZOOM
  const points = quad.map((p) => `${p.x},${p.y}`).join(' ')
  return (
    <div className="grid size-full place-items-center [container-type:size]">
      <div ref={box} className="relative touch-none select-none" style={{ aspectRatio: `${w} / ${h}`, width: `min(100cqw, ${(w / h) * 100}cqh)` }}>
        <img src={photo.url} alt="" draggable={false} className="size-full" />
        <svg aria-hidden viewBox={`0 0 ${w} ${h}`} className="absolute inset-0 size-full">
          <path fillRule="evenodd" d={`M0 0H${w}V${h}H0ZM${quad.map((p) => `${p.x} ${p.y}`).join('L')}Z`} className="fill-black/55" />
          <polygon points={points} className="fill-none stroke-fox" strokeWidth={2.5} vectorEffect="non-scaling-stroke" />
        </svg>
        {quad.map((p, i) => (
          <button
            key={i}
            type="button"
            aria-label={t(`corner.${NAMES[i]}`)}
            aria-describedby="corner-help"
            onKeyDown={(e) => key(e, i)}
            onPointerDown={(e) => down(e, i)}
            onPointerMove={(e) => {
              if (dragging !== i) return
              const to = at(e)
              move(i, { x: to.x + grip.current.x, y: to.y + grip.current.y })
            }}
            onPointerUp={() => setDragging(null)}
            onPointerCancel={() => setDragging(null)}
            className="absolute grid size-14 -translate-1/2 cursor-grab touch-none place-items-center rounded-full active:cursor-grabbing"
            style={{ left: `${(p.x / w) * 100}%`, top: `${(p.y / h) * 100}%` }}
          >
            <span className={cn('size-6 rounded-full border-[3px] border-fox bg-white/85 shadow-lift transition-opacity', dragging === i && 'opacity-40')} />
          </button>
        ))}
        {held && (
          <div
            aria-hidden
            className={cn('pointer-events-none absolute top-0 size-32 overflow-hidden rounded-full border-3 border-white bg-black shadow-float', held.x < w / 2 ? 'right-0' : 'left-0')}
          >
            <img src={photo.url} alt="" className="absolute max-w-none" style={{ width: w * scale, left: 61 - held.x * scale, top: 61 - held.y * scale }} />
            <span className="absolute top-1/2 left-1/2 h-px w-8 -translate-1/2 bg-fox" />
            <span className="absolute top-1/2 left-1/2 h-8 w-px -translate-1/2 bg-fox" />
          </div>
        )}
      </div>
      <p id="corner-help" className="sr-only">{t('corner.help')}</p>
    </div>
  )
}
