import { Fox } from './Fox'
import { useMascotText } from './text'
import type { FoxMode, FoxPageContext, FoxState } from './types'

export interface FoxButtonProps {
  state?: FoxState
  mode?: FoxMode
  /** Shows a small dot; the tip itself belongs into the page or the chat. */
  hasTip?: boolean
  /** The chat page is open. */
  active?: boolean
  context: FoxPageContext
  onOpenChat: (context: FoxPageContext) => void
  size?: number
  className?: string
}

/** The chat button of the mobile bar. With the mascot switched off it stays, with a plain icon. */
export function FoxButton({ state = 'idle', mode = 'full', hasTip = false, active = false, context, onOpenChat, size = 28, className = '' }: FoxButtonProps) {
  const text = useMascotText()
  const tip = hasTip && mode === 'full'
  return (
    <button
      type="button"
      className={`fox-button ${className}`.trim()}
      aria-current={active ? 'page' : undefined}
      onClick={() => onOpenChat(context)}
    >
      <span className="fox-button-icon">
        {mode === 'off' ? (
          <svg viewBox="0 0 24 24" width={size} height={size} aria-hidden="true">
            <path
              d="M5 4H19A2 2 0 0 1 21 6V15A2 2 0 0 1 19 17H10L5 21V17A2 2 0 0 1 3 15V6A2 2 0 0 1 5 4Z"
              fill="none"
              stroke="currentColor"
              strokeWidth="2"
              strokeLinejoin="round"
            />
          </svg>
        ) : (
          <Fox state={state} size={size} variant="mark" />
        )}
        {tip && <span className="fox-button-dot" />}
      </span>
      <span>{text.chat}</span>
      {tip && <span className="fox-visually-hidden">{text.newTip}</span>}
    </button>
  )
}
