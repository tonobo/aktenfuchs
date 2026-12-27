import { Fox } from './Fox'
import { useMascotText } from './text'
import type { FoxMode, FoxPageContext, FoxState, FoxTip } from './types'
import { useDrowsy } from './useDrowsy'
import { useCurrentTip } from './useTips'

const SLEEP_AFTER_MS = 120_000
const TIP_PAUSE_MS = 60_000

export interface FoxHelperProps {
  /** What the app is doing right now. While idle, the fox shows tips and dozes off by itself. */
  state?: FoxState
  mode?: FoxMode
  /** Tips in order of importance, already translated. Only the first open one is shown. */
  tips?: readonly FoxTip[]
  context: FoxPageContext
  onOpenChat: (context: FoxPageContext) => void
  /** "Don't show again": store it with `POST /tips/{key}/dismiss`. */
  onDismissTip?: (key: string) => void
  /** Called for a plain click on a tip's link; without it the browser follows the link. */
  onFollowTip?: (href: string, key: string) => void
  size?: number
  sleepAfterMs?: number
  tipPauseMs?: number
  className?: string
}

/**
 * The fox in the corner. It is laid out in the normal flow, tip above fox, and grows upwards when its
 * container aligns it to the bottom. Give it a place of its own (such as the end of the sidebar):
 * then it cannot cover content.
 */
export function FoxHelper(props: FoxHelperProps) {
  return props.mode === 'off' ? null : <ActiveHelper {...props} />
}

function ActiveHelper({
  state = 'idle',
  mode = 'full',
  tips = [],
  context,
  onOpenChat,
  onDismissTip,
  onFollowTip,
  size = 112,
  sleepAfterMs = SLEEP_AFTER_MS,
  tipPauseMs = TIP_PAUSE_MS,
  className = '',
}: FoxHelperProps) {
  const text = useMascotText()
  const drowsy = useDrowsy(sleepAfterMs)
  const { tip, close } = useCurrentTip(tips, mode === 'full', tipPauseMs)
  const shown = state !== 'idle' ? state : tip ? 'tip' : drowsy ? 'sleep' : 'idle'
  const ask = context.documentId && !context.noAi ? text.askDocument : text.ask
  const shut = ({ key, once }: FoxTip) => {
    close(key)
    if (once) onDismissTip?.(key)
  }
  const busy = shown !== 'idle' && shown !== 'tip'

  return (
    <div className={`fox-helper ${className}`.trim()}>
      <div role="status" className="fox-helper-live">
        {tip && (
          <div className="fox-tip" data-tip={tip.key}>
            <p>{tip.text}</p>
            <div className="fox-tip-actions">
              {tip.href && (
                <a
                  href={tip.href}
                  onClick={(event) => {
                    if (!onFollowTip || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
                    event.preventDefault()
                    onFollowTip(tip.href!, tip.key)
                    if (tip.once) shut(tip)
                  }}
                >
                  {text.openTip}
                </a>
              )}
              <button
                type="button"
                onClick={() => {
                  close(tip.key)
                  onDismissTip?.(tip.key)
                }}
              >
                {text.dismissTip}
              </button>
            </div>
            <button type="button" className="fox-tip-close" aria-label={text.closeTip} onClick={() => shut(tip)}>
              <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
                <path d="M3 3L13 13M13 3L3 13" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
              </svg>
            </button>
          </div>
        )}
      </div>
      <button type="button" className="fox-helper-ask" onClick={() => onOpenChat(context)}>
        <Fox state={shown} size={size} />
        <span className="fox-helper-label">{ask}</span>
      </button>
      {(context.noAi || busy) && <p className="fox-helper-note">{context.noAi ? text.noAi : text.state[shown]}</p>}
    </div>
  )
}
