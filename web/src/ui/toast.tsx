import { CheckIcon, CircleAlertIcon, XIcon } from 'lucide-react'
import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { i18n } from '@/i18n'
import { ApiError, isSignedOut } from '@/api'
import { isTyping } from '@/lib/hotkeys'

export type ToastInput = {
  title: string
  tone?: 'neutral' | 'success' | 'error'
  /** With `undo` also Z and Ctrl+Z do it. */
  action?: { label: string; onClick: () => void; undo?: boolean }
  /** Milliseconds; `Infinity` keeps it until it is closed. */
  duration?: number
  /** A toast with the same id replaces the earlier one. */
  id?: string
  /** What went wrong. */
  error?: unknown
  /** The toast went away and its action was not used. */
  onGone?: () => void
}
type Toast = ToastInput & { id: string }

let toasts: Toast[] = []
let serial = 0
const listeners = new Set<() => void>()
const set = (next: Toast[]) => {
  toasts = next
  listeners.forEach((l) => l())
}

export function toast(input: ToastInput): string {
  const id = input.id ?? `t${++serial}`
  // Only the newest shows. The ones below come up again if there is time left, for a second undo.
  const next = [...toasts.filter((t) => t.id !== id), { ...input, id }]
  const gone = next.slice(0, -3)
  set(next.slice(-3))
  gone.forEach((t) => t.onGone?.())
  return id
}
const take = (id: string) => {
  const found = toasts.find((t) => t.id === id)
  set(toasts.filter((t) => t.id !== id))
  return found
}
export const dismissToast = (id: string) => take(id)?.onGone?.()
/** After signing in again nobody needs to hear that they are signed out. */
export const dropSignedOutToasts = () => toasts.filter((t) => isSignedOut(t.error)).forEach((t) => dismissToast(t.id))
function act(id: string) {
  take(id)?.action?.onClick()
}

/** The usual answer to an action: it already happened, and it can be taken back. */
export const toastUndo = (title: string, onUndo: () => void) =>
  toast({ title, tone: 'success', duration: 8000, action: { label: i18n.t('undo'), onClick: onUndo, undo: true } })

/** Shows any thrown value in the user's language. */
export const toastError = (err: unknown) => toast({ title: errorText(err), tone: 'error', duration: 8000, error: err })

export function errorText(err: unknown): string {
  if (!(err instanceof ApiError)) return i18n.t('errors:unknown')
  // Some refusals have a reason that people can act on.
  const reason = Object.values(err.fields).find((r) => i18n.exists(`errors:reason.${r}`))
  return i18n.t(reason ? `errors:reason.${reason}` : `errors:${err.code}`)
}

export function Toaster() {
  const { t } = useTranslation()
  const items = useSyncExternalStore((l) => {
    listeners.add(l)
    return () => listeners.delete(l)
  }, () => toasts)
  const top = items.at(-1)
  const undo = top?.action?.undo ? top.id : null
  useEffect(() => {
    if (!undo) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() !== 'z' || e.shiftKey || e.altKey || e.repeat || e.isComposing || e.defaultPrevented || isTyping(e.target)) return
      e.preventDefault()
      act(undo)
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [undo])
  return (
    <section aria-label={t('notifications')} data-toasts className="pointer-events-none fixed top-[calc(env(safe-area-inset-top)+0.375rem)] left-[var(--toast-left)] z-[60] w-[var(--toast-width)] md:top-3">
      {/* The live region must exist before a message arrives, or it is not announced. */}
      <ol aria-live="polite">
        {items.map((i) => <ToastCard key={i.id} item={i} hidden={i !== top} />)}
      </ol>
    </section>
  )
}

function ToastCard({ item, hidden }: { item: Toast; hidden: boolean }) {
  const { t } = useTranslation()
  const [held, setHeld] = useState(false)
  const left = useRef(item.duration ?? 5000)
  useEffect(() => {
    if (held || left.current === Infinity) return
    const started = Date.now()
    const timer = setTimeout(() => dismissToast(item.id), left.current)
    return () => {
      clearTimeout(timer)
      // Leave enough time to read on after the pointer has moved away.
      left.current = Math.max(1500, left.current - (Date.now() - started))
    }
  }, [held, item.id])
  return (
    <li
      hidden={hidden}
      onPointerEnter={() => setHeld(true)}
      onPointerLeave={() => setHeld(false)}
      onFocus={() => setHeld(true)}
      onBlur={() => setHeld(false)}
      className="pointer-events-auto flex min-h-12 w-full animate-rise items-center gap-2.5 rounded-md bg-ink py-0.5 pr-1 pl-3.5 text-sm font-medium text-sheet shadow-float [&[hidden]]:hidden"
    >
      {item.tone === 'success' && <CheckIcon aria-hidden className="size-4 shrink-0" strokeWidth={2.5} />}
      {item.tone === 'error' && <CircleAlertIcon aria-hidden className="size-4 shrink-0" />}
      <span className="line-clamp-3 flex-1 py-0.5 leading-snug max-md:text-[0.8125rem] max-md:leading-[1.15]">{item.title}{item.action?.undo && <span className="sr-only">{` ${t('undoKey')}`}</span>}</span>
      {item.action && (
        <button
          type="button"
          aria-keyshortcuts={item.action.undo ? 'Z Control+Z' : undefined}
          onClick={() => act(item.id)}
          className={cn('h-10 shrink-0 rounded-sm px-3 font-bold text-[#ffa873] hover:bg-sheet/10 dark:text-[#a93d0b]')}
        >
          {item.action.label}
          {item.action.undo && <kbd aria-hidden className="ml-2 rounded-xs border border-current/40 px-1 font-sans text-xs font-medium pointer-coarse:hidden max-md:hidden">Z</kbd>}
        </button>
      )}
      <button type="button" aria-label={t('close')} onClick={() => dismissToast(item.id)} className="grid size-10 shrink-0 place-items-center rounded-sm opacity-70 hover:bg-sheet/10 hover:opacity-100">
        <XIcon className="size-4" />
      </button>
    </li>
  )
}
