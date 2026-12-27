import { useEffect, useState } from 'react'
import type { FoxTip } from './types'

const STORAGE_KEY = 'aktenfuchs:closed-tips'

function readClosed(): string[] {
  try {
    const stored: unknown = JSON.parse(sessionStorage.getItem(STORAGE_KEY) ?? '[]')
    return Array.isArray(stored) ? stored.filter((key) => typeof key === 'string') : []
  } catch {
    return []
  }
}

function writeClosed(keys: string[]) {
  try {
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify(keys))
  } catch {
    // Without storage a closed tip stays away until the page is reloaded.
  }
}

/**
 * Picks the one tip to show. A closed tip stays away for the session,
 * and the next one waits, so that closing never just reveals another.
 */
export function useCurrentTip(tips: readonly FoxTip[], enabled: boolean, pauseMs: number) {
  const [closed, setClosed] = useState(readClosed)
  const [pausing, setPausing] = useState(false)

  useEffect(() => {
    if (!pausing) return
    const timer = setTimeout(() => setPausing(false), pauseMs)
    return () => clearTimeout(timer)
  }, [pausing, pauseMs])

  const close = (key: string) => {
    const next = [...new Set([...readClosed(), ...closed, key])]
    writeClosed(next)
    setClosed(next)
    setPausing(true)
  }

  const tip = enabled && !pausing ? tips.find(({ key }) => !closed.includes(key)) : undefined
  return { tip, close }
}
