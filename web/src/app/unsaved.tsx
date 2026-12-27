import { useBlocker } from '@tanstack/react-router'
import { useCallback, useLayoutEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { ConfirmDialog } from '@/ui/overlay'
import { writesAtRisk } from './writes'

type Question = { title: string; text: string; leave: string }
const forms = new Map<symbol, Question | undefined>()
let over = false

/** The session has ended: the page goes away in any case, and nothing may hold it. */
export const stopGuarding = () => void (over = true)
export const isGuarding = () => !over
export const hasUnsaved = () => !over && forms.size > 0
const drafts = new Set<() => boolean>()
/** For text that may be left behind within the app, because it comes back, but not when the session ends. */
export const keepDrafts = (has: () => boolean) => void drafts.add(has)
/** Whether somebody has typed something that is nowhere but on this page. */
export const hasTyped = () => hasUnsaved() || (!over && [...drafts].some((has) => has()))
/** Also counts changes that the page shows as done and that have not arrived yet. They go on while people stay in the app. */
export const wouldLose = () => hasUnsaved() || (!over && writesAtRisk())

/**
 * Asks before a page with unsaved input is left, by any link, "back" or closing the tab.
 * Pass whether something would be lost. Call the returned function right before leaving
 * the page yourself after saving, when `dirty` is still true:
 *
 *     const saved = useUnsaved(name !== channel.name)
 *     onSuccess: () => { saved(); void navigate(…) }
 *
 * `question` replaces the usual words where leaving means more than typing something again.
 *
 * Changes of the search part of the address on the same page never ask.
 */
export function useUnsaved(dirty: boolean, question?: Question): () => void {
  const id = useRef(Symbol('form'))
  const { title, text, leave } = question ?? {}
  useLayoutEffect(() => {
    const key = id.current
    if (!dirty) return
    forms.set(key, title && text && leave ? { title, text, leave } : undefined)
    return () => void forms.delete(key)
  }, [dirty, title, text, leave])
  return useCallback(() => void forms.delete(id.current), [])
}

/** Fields that save when they are left get the chance to do so first. */
async function stillUnsaved() {
  if (!hasUnsaved()) return false
  if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
  await new Promise((resolve) => setTimeout(resolve))
  return hasUnsaved()
}

/** The question itself. Stands once in the layout. */
export function UnsavedGuard() {
  const { t } = useTranslation('shell')
  const leaving = useBlocker({
    shouldBlockFn: ({ current, next }) => current.pathname !== next.pathname && stillUnsaved(),
    enableBeforeUnload: wouldLose,
    withResolver: true,
  })
  const own = [...forms.values()].find(Boolean)
  return (
    <ConfirmDialog
      open={leaving.status === 'blocked'}
      onOpenChange={(open) => !open && leaving.reset?.()}
      title={own?.title ?? t('unsaved.title')}
      description={own?.text ?? t('unsaved.text')}
      confirmLabel={own?.leave ?? t('unsaved.leave')}
      onConfirm={() => leaving.proceed?.()}
    />
  )
}
