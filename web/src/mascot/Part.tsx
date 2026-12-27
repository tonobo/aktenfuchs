import type { ReactNode } from 'react'

/**
 * A joint: the outer group holds the pose, the inner one runs the loop (`fx-head` and `fx-head-loop`).
 * They must stay apart. Chromium drops translate, rotate and scale of an SVG element
 * while a transform animation runs on that same element.
 */
export function Part({ name, children }: { name: string; children: ReactNode }) {
  const loop = name
    .split(' ')
    .map((part) => `${part}-loop`)
    .join(' ')
  return (
    <g className={name}>
      <g className={loop}>{children}</g>
    </g>
  )
}
