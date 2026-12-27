import type { PageOp } from '@/api'

export type Edit = { rotate?: number; delete?: boolean }

/** Only pages that really change; a page that goes away needs no rotation. */
export function pageOps(edits: Record<number, Edit>): PageOp[] {
  return Object.entries(edits).flatMap(([n, e]): PageOp[] => {
    const page = Number(n)
    if (e.delete) return [{ page, delete: true }]
    const rotate = (e.rotate ?? 0) % 360
    return rotate === 90 || rotate === 180 || rotate === 270 ? [{ page, rotate }] : []
  })
}

/** Cuts lie after a page: `{2}` of 5 pages gives 1–2 and 3–5. */
export function rangesOf(cuts: ReadonlySet<number>, count: number): [number, number][] {
  const ends = [...cuts].filter((c) => c > 0 && c < count).sort((a, b) => a - b)
  return [...ends, count].map((end, i) => [(ends[i - 1] ?? 0) + 1, end])
}
