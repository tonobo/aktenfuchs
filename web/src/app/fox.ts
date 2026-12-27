import type { FoxState } from '@/mascot'
import { createStore } from '@/lib/store'

/** Longer activities by name; the one that started last is shown. */
const activities = new Map<string, FoxState>()
const shown = createStore<FoxState>('idle')
let flash: { state: FoxState; timer: ReturnType<typeof setTimeout> } | undefined

const update = () => shown.set(flash?.state ?? [...activities.values()].at(-1) ?? 'idle')

/** Says what the app is busy with: `setFoxActivity('chat', 'search')`, later `setFoxActivity('chat', null)`. */
export function setFoxActivity(name: string, state: FoxState | null) {
  activities.delete(name)
  if (state) activities.set(name, state)
  update()
}

/** A short reaction, such as `joy` after filing. */
export function flashFox(state: FoxState, ms = 1800) {
  clearTimeout(flash?.timer)
  flash = {
    state,
    timer: setTimeout(() => {
      flash = undefined
      update()
    }, ms),
  }
  update()
}

export const useFoxState = shown.use
