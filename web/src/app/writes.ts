import type { MutationCache } from '@tanstack/react-query'
import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { dismissToast, toast } from '@/ui/toast'

/** Changes of documents reach the server in the order in which they happened: a quick undo after the action itself. */
export const inOrder = { id: 'document-actions' }

type AnyMutation = ReturnType<MutationCache['getAll']>[number]

/** A small request that has just begun arrives even if the page is closed. After this time it may well not. */
const SLOW_MS = 2000
const TOAST = 'writes'

let cache: MutationCache | null = null
/** The client says which changes are on their way. */
export const followWrites = (mutations: MutationCache) => void (cache = mutations)

/** Changes that the page shows already, or that wait for one of those. */
const shown = (m: AnyMutation) => m.state.status === 'pending' && Boolean(m.options.onMutate ?? m.options.scope)
const pending = () => cache?.getAll().filter(shown) ?? []
const isSlow = (m: AnyMutation) => Date.now() - m.state.submittedAt >= SLOW_MS

/** Whether closing the page now could lose a change that it shows as done. */
export const writesAtRisk = () => pending().some((m) => m.state.isPaused || isSlow(m))

/** Says so while changes have been on their way for long. Phones do not ask when a page is closed. */
export function useSlowWrites() {
  const { t } = useTranslation('shell')
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    let said = 0
    const look = () => {
      clearTimeout(timer)
      const all = pending()
      const count = all.some(isSlow) ? all.length : 0
      if (count !== said) {
        if (count) toast({ id: TOAST, title: t('writes.waiting', { count }), duration: Infinity })
        else dismissToast(TOAST)
        said = count
      }
      if (all.length && !count) timer = setTimeout(look, SLOW_MS)
    }
    const unsubscribe = cache?.subscribe(look)
    look()
    return () => {
      clearTimeout(timer)
      unsubscribe?.()
      if (said) dismissToast(TOAST)
    }
  }, [t])
}
