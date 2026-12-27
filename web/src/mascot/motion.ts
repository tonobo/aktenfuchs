const CARRY_OVER_MS = 300
// Props are left out: they fade in at the start of their own motion.
const LOOPING_PARTS =
  '.fx-figure, .fx-shadow, .fx-body, .fx-loaf, .fx-head, .fx-ear, .fx-eye, .fx-arm, .fx-fore, .fx-seg'
    .replaceAll(',', '-loop,')
    .concat('-loop, .fx-snout, .fx-grip, .fx-flying')

interface Frame {
  transform: string
  opacity: string
}

const read = (part: Element): Frame => {
  const { transform, opacity } = getComputedStyle(part)
  return { transform, opacity }
}

/**
 * Switches the pose. CSS transitions blend the poses, but a loop that is replaced stops where it is.
 * What the old loop had left over is therefore added on top of the new one and fades out.
 * Returns the running animations, so that the next change can take over from them.
 */
export function changeState(svg: SVGSVGElement, state: string, running: Animation[], animate: boolean): Animation[] {
  if (svg.dataset.state === state) return running
  if (!animate || typeof svg.animate !== 'function' || typeof DOMMatrix !== 'function') {
    running.forEach((animation) => animation.cancel())
    svg.dataset.state = state
    return []
  }

  const parts = [...svg.querySelectorAll(LOOPING_PARTS)]
  const before = parts.map(read)
  running.forEach((animation) => animation.cancel())
  svg.dataset.state = state
  const after = parts.map(read)

  const started: Animation[] = []
  const timing = { duration: CARRY_OVER_MS, easing: 'cubic-bezier(0.3, 0, 0.2, 1)' }
  parts.forEach((part, i) => {
    if (before[i].transform !== after[i].transform) {
      const rest = new DOMMatrix(after[i].transform).inverse().multiply(new DOMMatrix(before[i].transform))
      started.push(part.animate([{ transform: rest.toString() }, { transform: 'none' }], { ...timing, composite: 'add' }))
    }
    if (before[i].opacity !== after[i].opacity) {
      started.push(part.animate([{ opacity: before[i].opacity }, { opacity: after[i].opacity }], timing))
    }
  })
  return started
}
