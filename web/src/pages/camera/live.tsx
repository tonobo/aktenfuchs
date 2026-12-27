import { CameraOffIcon, ImagePlusIcon, RefreshCwIcon, ZapIcon, ZapOffIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { Button, IconButton, Spinner } from '@/ui'
import { findSheet } from './pictures'
import { distance, mapQuad, type Quad } from './scan/raster'
import { useCamera } from './use-camera'

type Seen = { quad: Quad | null; width: number; height: number }

/** The camera picture with the outline of the sheet it sees. */
export function Live({ enabled, busy, onShoot, onPick, children }: { enabled: boolean; busy: boolean; onShoot: (video: HTMLVideoElement) => void; onPick: () => void; children: ReactNode }) {
  const { t } = useTranslation('camera')
  const { video, state, torch, toggleTorch, retry } = useCamera(enabled)
  const seen = useOutline(video, enabled && state === 'on' && !busy)
  const [flash, setFlash] = useState(0)
  const shoot = () => {
    if (!video.current || busy) return
    setFlash((n) => n + 1)
    onShoot(video.current)
  }
  if (state === 'denied' || state === 'none') {
    return (
      <>
        <div className="grid min-h-0 flex-1 place-items-center overflow-y-auto p-6">
          <div className="flex max-w-sm flex-col items-center gap-4 text-center">
            <CameraOffIcon aria-hidden className="size-12 text-ink-2" strokeWidth={1.5} />
            <h2 className="text-xl">{t(`${state}.title`)}</h2>
            <p className="text-ink-2">{t(`${state}.text`)}</p>
            <div className="flex flex-wrap justify-center gap-2">
              <Button variant="primary" size="lg" busy={busy} icon={<ImagePlusIcon />} onClick={onPick}>{t('pick')}</Button>
              <Button size="lg" variant="quiet" icon={<RefreshCwIcon />} onClick={retry}>{t('retry')}</Button>
            </div>
          </div>
        </div>
        <div className="flex justify-end px-4 pb-[calc(1rem+env(safe-area-inset-bottom))] empty:hidden">{children}</div>
      </>
    )
  }
  return (
    <>
      <div className="relative min-h-0 flex-1 overflow-hidden">
        {/* The whole picture is visible: what is on the screen is what will be scanned. */}
        <video ref={video} playsInline muted aria-label={t('video')} className="absolute inset-0 size-full object-contain" />
        {seen.width > 0 && (
          <svg aria-hidden viewBox={`0 0 ${seen.width} ${seen.height}`} className={cn('absolute inset-0 size-full transition-opacity duration-200', seen.quad ? 'opacity-100' : 'opacity-0')}>
            {seen.quad && <polygon points={seen.quad.map((p) => `${p.x},${p.y}`).join(' ')} className="fill-fox/20 stroke-fox" strokeWidth={3} strokeLinejoin="round" vectorEffect="non-scaling-stroke" />}
          </svg>
        )}
        {flash > 0 && <span key={flash} aria-hidden className="pointer-events-none absolute inset-0 bg-white opacity-0 motion-safe:animate-[shutter_220ms_ease-out]" />}
        {state === 'starting' && <div className="absolute inset-0 grid place-items-center"><Spinner className="size-8" /></div>}
        <p role="status" className="pointer-events-none absolute inset-x-0 bottom-4 text-center">
          <span className="rounded-full bg-black/65 px-4 py-2 text-sm font-semibold text-white">{t(state === 'starting' ? 'starting' : seen.quad ? 'found' : 'searching')}</span>
        </p>
      </div>
      <div className="grid grid-cols-[1fr_auto_1fr] items-center gap-4 px-4 pt-4 pb-[calc(1.25rem+env(safe-area-inset-bottom))]">
        <div className="flex gap-1">
          <IconButton label={t('pick')} onClick={onPick}><ImagePlusIcon /></IconButton>
          {torch !== null && <IconButton label={t(torch ? 'torchOff' : 'torchOn')} active={torch} onClick={() => void toggleTorch()}>{torch ? <ZapOffIcon /> : <ZapIcon />}</IconButton>}
        </div>
        <button
          type="button"
          aria-label={t('shoot')}
          disabled={state !== 'on' || busy}
          onClick={shoot}
          className="grid size-19 place-items-center rounded-full border-4 border-white/90 p-1 transition-transform duration-100 active:scale-94 disabled:opacity-50"
        >
          <span className="grid size-full place-items-center rounded-full bg-fox text-on-fox">{busy && <Spinner className="size-7" />}</span>
        </button>
        <div className="flex justify-end">{children}</div>
      </div>
    </>
  )
}

/** Looks for the sheet a few times a second and calms the outline down. */
function useOutline(video: React.RefObject<HTMLVideoElement | null>, active: boolean): Seen {
  const [seen, setSeen] = useState<Seen>({ quad: null, width: 0, height: 0 })
  const last = useRef<Quad | null>(null)
  useEffect(() => {
    if (!active) return
    const canvas = document.createElement('canvas')
    let misses = 0
    let timer = 0
    const look = () => {
      const el = video.current
      let took = 0
      if (el && el.videoWidth > 0 && el.readyState >= 2) {
        const start = performance.now()
        const quad = findSheet(el, 240, canvas)
        took = performance.now() - start
        const before = last.current
        if (quad) {
          misses = 0
          const near = before !== null && quad.every((p, i) => distance(p, before[i]) < el.videoWidth * 0.06)
          let i = 0
          last.current = near ? mapQuad(quad, (p) => { const o = before[i++]; return { x: (p.x + o.x) / 2, y: (p.y + o.y) / 2 } }) : quad
        } else if (++misses > 2) last.current = null
        setSeen({ quad: last.current, width: el.videoWidth, height: el.videoHeight })
      }
      // Slow phones look less often, so the picture stays smooth.
      timer = window.setTimeout(look, Math.max(110, took * 3))
    }
    look()
    return () => {
      window.clearTimeout(timer)
      last.current = null
      canvas.width = 0
    }
  }, [active, video])
  return seen
}
