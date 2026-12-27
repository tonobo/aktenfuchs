import { useEffect, useRef } from 'react'

type Handler = (e: KeyboardEvent) => void
/** `'j'`, `'?'`, `'Enter'`, `'mod+k'` (Ctrl or Cmd) or a sequence such as `'g i'`. */
export type HotkeyMap = Record<string, Handler>

const SEQUENCE_MS = 1200

export function isTyping(target: EventTarget | null) {
  return target instanceof HTMLElement && (target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName))
}

/** Focus inside a dialog or menu: page shortcuts must not reach through it. */
const inOverlay = () => document.querySelector('[role="dialog"], [role="alertdialog"], [role="menu"]') !== null

/**
 * Page-wide shortcuts. They stay silent while someone types and while a dialog is open;
 * only `mod+…` works in text fields. `Enter` and space on a button or link keep their meaning.
 */
export function useHotkeys(map: HotkeyMap, enabled = true) {
  const latest = useRef(map)
  useEffect(() => {
    latest.current = map
  })
  useEffect(() => {
    if (!enabled) return
    let prefix = ''
    let prefixAt = 0
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || e.altKey || inOverlay()) return
      const mod = e.ctrlKey || e.metaKey
      if (!mod && isTyping(e.target)) return
      if ((e.key === 'Enter' || e.key === ' ') && e.target instanceof HTMLElement && e.target.closest('button, a, summary, [role="button"], [role="checkbox"], [role="switch"], [role="tab"]')) return
      const key = e.key.length === 1 ? e.key.toLowerCase() : e.key
      const pending = Date.now() - prefixAt < SEQUENCE_MS ? prefix : ''
      const run = latest.current[mod ? `mod+${key}` : `${pending}${key}`]
      prefix = ''
      if (run) {
        e.preventDefault()
        run(e)
      } else if (!mod && Object.keys(latest.current).some((k) => k.startsWith(`${key} `))) {
        prefix = `${key} `
        prefixAt = Date.now()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [enabled])
}

export const modKey = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.userAgent) ? '⌘' : 'Ctrl'
