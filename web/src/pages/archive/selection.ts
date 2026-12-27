import { useCallback, useEffect, useRef, useState } from 'react'
import type { Document } from '@/api'

export type Selection = ReadonlyMap<string, Document>
const NONE: Selection = new Map()

/** Chosen documents in the order they were chosen. Another list (`key`) starts empty. */
export function useSelection(key: string, docs: readonly Document[]) {
  const [state, setState] = useState<{ key: string; on: boolean; chosen: Selection }>({ key, on: false, chosen: NONE })
  const current = state.key === key ? state : { key, on: false, chosen: NONE }
  const latest = useRef({ docs, current })
  useEffect(() => {
    latest.current = { docs, current }
  })
  const anchor = useRef<string | null>(null)

  const set = useCallback((chosen: Selection, on: boolean) => {
    const next = { key: latest.current.current.key, on, chosen }
    latest.current.current = next
    setState(next)
  }, [])
  const clear = useCallback(() => {
    anchor.current = null
    set(NONE, false)
  }, [set])
  const toggle = useCallback((doc: Document, range = false) => {
    const { docs: all, current: { chosen, on } } = latest.current
    const next = new Map(chosen)
    const from = range && anchor.current ? all.findIndex((d) => d.id === anchor.current) : -1
    const to = all.findIndex((d) => d.id === doc.id)
    if (from >= 0 && to >= 0) for (const d of all.slice(Math.min(from, to), Math.max(from, to) + 1)) next.set(d.id, d)
    else if (!next.delete(doc.id)) next.set(doc.id, doc)
    anchor.current = doc.id
    set(next, on || next.size > 0)
  }, [set])
  return {
    chosen: current.chosen,
    /** Rows select instead of opening. */
    selecting: current.on,
    start: useCallback(() => set(latest.current.current.chosen, true), [set]),
    choose: useCallback((list: readonly Document[]) => set(new Map(list.map((d) => [d.id, d])), true), [set]),
    toggle,
    clear,
  }
}
