import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { Document } from '@/api'

/** Documents per block. For grids it is divisible by 2 to 6 columns, so that a block ends with a full row. */
const LIST = 10
const GRID = 60
/** Heights measured before, so that going back finds the same scroll position. */
const heights = new Map<string, number>()

/** Where blocks begin: at the start of a group once there is enough, and every `size` documents within a long group. */
export function blockStarts<T>(items: readonly T[], groupOf: (x: T) => string | undefined, size: number): number[] {
  const starts: number[] = []
  let group: string | undefined
  let groupStart = 0
  items.forEach((x, i) => {
    const g = groupOf(x)
    const changed = i === 0 || g !== group
    if (changed) groupStart = i
    group = g
    const last = starts.at(-1)
    if (last === undefined || (changed ? i - last >= size / 2 : (i - groupStart) % size === 0)) starts.push(i)
  })
  return starts
}

/**
 * Draws only what is near the screen. Rows may have any height: they are grouped
 * into blocks, and a block far away is replaced by an empty box of the
 * height it had. Works for lists and grids alike.
 */
export function Windowed({ docs, groupOf, grid, layout, estimate, children }: {
  docs: readonly Document[]
  groupOf: (d: Document) => string | undefined
  grid: boolean
  /** Changes when rows get another height, such as `list-wide`. */
  layout: string
  /** Height of a block that was never drawn. */
  estimate: (count: number) => number
  children: (docs: readonly Document[], offset: number) => ReactNode
}) {
  const blocks = useMemo(() => blockStarts(docs, groupOf, grid ? GRID : LIST).map((from, i, all) => ({ from, docs: docs.slice(from, all[i + 1]) })), [docs, groupOf, grid])
  return blocks.map(({ from, docs: block }, i) => (
    <Block key={`${layout}:${i}`} id={`${layout}:${block[0]?.id}:${block.length}`} first={i === 0} estimate={estimate(block.length)}>
      {() => children(block, from)}
    </Block>
  ))
}

function Block({ id, first, estimate, children }: { id: string; first: boolean; estimate: number; children: () => ReactNode }) {
  const box = useRef<HTMLDivElement>(null)
  const [near, setNear] = useState(first)
  useEffect(() => {
    if (!box.current) return
    // While the page is busy several changes arrive at once; only the last one counts.
    const observer = new IntersectionObserver((entries) => setNear(entries.at(-1)?.isIntersecting ?? false), { rootMargin: '1200px 0px' })
    observer.observe(box.current)
    return () => observer.disconnect()
  }, [])
  useLayoutEffect(() => {
    const height = near ? box.current?.offsetHeight : 0
    if (height) heights.set(id, height)
  })
  return <div ref={box} style={near ? undefined : { height: heights.get(id) ?? estimate }}>{near && children()}</div>
}

/** Calls `onNear` when the end of the list comes close, and again as long as it stays close. */
export const EndSentinel = memo(function EndSentinel({ onNear, active }: { onNear: () => void; active: boolean }) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!ref.current || !active) return
    const observer = new IntersectionObserver((entries) => entries.at(-1)?.isIntersecting && onNear(), { rootMargin: '1600px 0px' })
    observer.observe(ref.current)
    return () => observer.disconnect()
  }, [onNear, active])
  return <div ref={ref} aria-hidden />
})
