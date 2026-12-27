import { areaOf, isConvex, type Point, type Quad, type Raster } from './raster'

/**
 * Finds the sheet of paper in a small picture (some hundred pixels wide).
 *
 * Straight edges are collected with a Hough transform, every plausible set of
 * four lines is scored by how much real edge lies under its sides, and the
 * winner is fitted to the edge points. Returns null rather than a bad guess.
 */
export function detectQuad(img: Raster): Quad | null {
  const g = gradients(img)
  const lines = strongestLines(g)
  const best = bestQuad(lines, g)
  return best && refine(best, g)
}

type Gradients = { width: number; height: number; gx: Float32Array; gy: Float32Array; mag: Float32Array; threshold: number }
/** `x·cos + y·sin = rho` */
type Line = { cos: number; sin: number; rho: number; angle: number }

const ANGLES = 180
const LINES = 18
/** Weakest step in brightness (of 255) that still counts as an edge. */
const FAINTEST = 7

function gradients({ width, height, data }: Raster): Gradients {
  const n = width * height
  const gx = new Float32Array(n)
  const gy = new Float32Array(n)
  const mag = new Float32Array(n)
  // Per colour channel, so white paper on a pale but coloured table still has an edge.
  for (let c = 0; c < 3; c++) {
    let plane = new Float32Array(n)
    for (let i = 0; i < n; i++) plane[i] = data[i * 4 + c]!
    plane = blur(blur(plane, width, height), width, height)
    for (let y = 1; y < height - 1; y++) {
      for (let x = 1; x < width - 1; x++) {
        const i = y * width + x
        const nw = plane[i - width - 1], no = plane[i - width], ne = plane[i - width + 1]
        const we = plane[i - 1], ea = plane[i + 1]
        const sw = plane[i + width - 1], so = plane[i + width], se = plane[i + width + 1]
        const dx = (ne + 2 * ea + se - nw - 2 * we - sw) / 4
        const dy = (sw + 2 * so + se - nw - 2 * no - ne) / 4
        const m = Math.hypot(dx, dy)
        if (m > mag[i]) {
          mag[i] = m
          gx[i] = dx
          gy[i] = dy
        }
      }
    }
  }
  // The strongest tenth of the picture are edges, whatever the light is like.
  const histogram = new Uint32Array(256)
  for (let i = 0; i < n; i++) histogram[Math.min(255, mag[i] | 0)]++
  let above = 0
  let threshold = 255
  while (threshold > FAINTEST && above + histogram[threshold] < n * 0.1) above += histogram[threshold--]
  // But a crisp edge must not hide a softer side of the same sheet.
  return { width, height, gx, gy, mag, threshold: Math.min(threshold, 12) }
}

function blur(src: Float32Array, width: number, height: number): Float32Array<ArrayBuffer> {
  const tmp = new Float32Array(src.length)
  const out = new Float32Array(src.length)
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width; x++) {
      const i = y * width + x
      tmp[i] = (src[x ? i - 1 : i] + 2 * src[i] + src[x < width - 1 ? i + 1 : i]) / 4
    }
  }
  for (let i = 0; i < src.length; i++) out[i] = (tmp[i < width ? i : i - width] + 2 * tmp[i] + tmp[i >= src.length - width ? i : i + width]) / 4
  return out
}

function strongestLines(g: Gradients): Line[] {
  const { width, height, gx, gy, mag, threshold } = g
  const reach = Math.ceil(Math.hypot(width, height))
  const rhos = 2 * reach + 1
  const votes = new Float32Array(ANGLES * rhos)
  const cos = Array.from({ length: ANGLES }, (_, a) => Math.cos((a * Math.PI) / ANGLES))
  const sin = Array.from({ length: ANGLES }, (_, a) => Math.sin((a * Math.PI) / ANGLES))
  for (let y = 1; y < height - 1; y++) {
    for (let x = 1; x < width - 1; x++) {
      const i = y * width + x
      const m = mag[i]
      if (m < threshold) continue
      // Only the crest of an edge votes, or thick edges drown the rest.
      const sx = Math.abs(gx[i]) > Math.abs(gy[i]) * 0.414 ? Math.sign(gx[i]) : 0
      const sy = Math.abs(gy[i]) > Math.abs(gx[i]) * 0.414 ? Math.sign(gy[i]) : 0
      if (m < mag[i + sy * width + sx] || m <= mag[i - sy * width - sx]) continue
      const middle = Math.round((Math.atan2(gy[i], gx[i]) * ANGLES) / Math.PI)
      for (let d = -3; d <= 3; d++) {
        const a = (((middle + d) % ANGLES) + ANGLES) % ANGLES
        const rho = Math.round(x * cos[a] + y * sin[a]) + reach
        votes[a * rhos + rho] += 1 - Math.abs(d) * 0.15
      }
    }
  }
  const lines: Line[] = []
  const enough = Math.min(width, height) * 0.12
  while (lines.length < LINES) {
    let top = 0
    for (let i = 1; i < votes.length; i++) if (votes[i] > votes[top]) top = i
    if (votes[top] < enough) break
    const a = Math.floor(top / rhos)
    const rho = (top % rhos) - reach
    lines.push({ cos: cos[a], sin: sin[a], rho, angle: a })
    // Neighbours describe the same edge. Across 180° the sign of rho flips.
    for (let d = -6; d <= 6; d++) {
      const wrapped = a + d < 0 || a + d >= ANGLES
      const b = (a + d + ANGLES) % ANGLES
      const at = (wrapped ? -rho : rho) + reach
      for (let r = Math.max(0, at - 5); r <= Math.min(rhos - 1, at + 5); r++) votes[b * rhos + r] = 0
    }
  }
  return lines
}

const between = (a: Line, b: Line) => {
  const d = Math.abs(a.angle - b.angle)
  return Math.min(d, ANGLES - d)
}

function cross(a: Line, b: Line): Point | null {
  const det = a.cos * b.sin - a.sin * b.cos
  if (Math.abs(det) < 0.3) return null
  return { x: (a.rho * b.sin - b.rho * a.sin) / det, y: (b.rho * a.cos - a.rho * b.cos) / det }
}

function bestQuad(lines: Line[], g: Gradients): Quad | null {
  const { width, height } = g
  const margin = Math.max(width, height) * 0.02
  const inside = (p: Point) => p.x >= -margin && p.y >= -margin && p.x <= width + margin && p.y <= height + margin
  const pairs: [Line, Line][] = []
  lines.forEach((a, i) => lines.slice(i + 1).forEach((b) => between(a, b) <= 35 && pairs.push([a, b])))
  let best: Quad | null = null
  let bestScore = 0.52
  for (let i = 0; i < pairs.length; i++) {
    for (let j = i + 1; j < pairs.length; j++) {
      const [a, b] = pairs[i]
      const [c, d] = pairs[j]
      if (between(a, c) < 45 || between(a, d) < 45 || between(b, c) < 45 || between(b, d) < 45) continue
      const p = cross(a, c)
      const q = cross(a, d)
      const r = cross(b, d)
      const s = cross(b, c)
      if (!p || !q || !r || !s || ![p, q, r, s].every(inside)) continue
      const quad = upright([p, q, r, s])
      if (!isConvex(quad)) continue
      const share = areaOf(quad) / (width * height)
      if (share < 0.1) continue
      // Even a perfect frame of this size could not win.
      const size = 0.55 + 0.45 * Math.sqrt(Math.min(1, share))
      if (size <= bestScore) continue
      const sides = quad.map((from, k) => support(from, quad[(k + 1) % 4], g))
      const weakest = Math.min(...sides)
      if (weakest < 0.35) continue
      const score = size * (0.6 * (sides.reduce((x, y) => x + y) / 4) + 0.4 * weakest)
      if (score > bestScore) {
        best = quad
        bestScore = score
      }
    }
  }
  return best
}

/** Clockwise, starting with the corner nearest to the top left. */
export function upright(points: [Point, Point, Point, Point]): Quad {
  const cx = points.reduce((s, p) => s + p.x, 0) / 4
  const cy = points.reduce((s, p) => s + p.y, 0) / 4
  const round = [...points].sort((a, b) => Math.atan2(a.y - cy, a.x - cx) - Math.atan2(b.y - cy, b.x - cx))
  const first = round.reduce((m, p, i) => (p.x + p.y < round[m].x + round[m].y ? i : m), 0)
  return [round[first], round[(first + 1) % 4], round[(first + 2) % 4], round[(first + 3) % 4]]
}

/** How much of a side lies on an edge that runs along it. Paper is usually brighter than what it lies on. */
function support(from: Point, to: Point, g: Gradients): number {
  const length = Math.hypot(to.x - from.x, to.y - from.y)
  // Clockwise with y pointing down: the inside is on the right hand.
  const nx = -(to.y - from.y) / length
  const ny = (to.x - from.x) / length
  const steps = Math.max(8, Math.min(60, Math.round(length / 4)))
  let sum = 0
  for (let k = 0; k < steps; k++) {
    const t = (k + 0.5) / steps
    const x = from.x + (to.x - from.x) * t
    const y = from.y + (to.y - from.y) * t
    let hit = 0
    for (let o = -1.5; o <= 1.5; o += 1) {
      const px = Math.round(x + nx * o)
      const py = Math.round(y + ny * o)
      if (px < 1 || py < 1 || px >= g.width - 1 || py >= g.height - 1) continue
      const i = py * g.width + px
      const m = g.mag[i]
      if (m < g.threshold) continue
      const along = (g.gx[i] * nx + g.gy[i] * ny) / m
      if (along > 0.9) hit = 1
      else if (along < -0.9) hit = Math.max(hit, 0.7)
    }
    sum += hit
  }
  return sum / steps
}

/** The Hough grid is coarse: fit each side to the edge crests next to it. */
function refine(quad: Quad, g: Gradients): Quad {
  const fitted = quad.map((from, k): Line => {
    const to = quad[(k + 1) % 4]
    const length = Math.hypot(to.x - from.x, to.y - from.y)
    const nx = -(to.y - from.y) / length
    const ny = (to.x - from.x) / length
    const points: Point[] = []
    for (let s = length * 0.04; s < length * 0.96; s += 1) {
      const x = from.x + ((to.x - from.x) * s) / length
      const y = from.y + ((to.y - from.y) * s) / length
      let bestAt = 0
      let bestValue = g.threshold
      const value = (o: number) => sample(g, x + nx * o, y + ny * o, nx, ny)
      for (let o = -4; o <= 4; o++) {
        const v = value(o)
        if (v > bestValue) {
          bestValue = v
          bestAt = o
        }
      }
      if (bestValue === g.threshold) continue
      const before = value(bestAt - 1)
      const after = value(bestAt + 1)
      const bend = before - 2 * bestValue + after
      const o = bestAt + (bend < 0 ? Math.max(-0.5, Math.min(0.5, (before - after) / (2 * bend))) : 0)
      points.push({ x: x + nx * o, y: y + ny * o })
    }
    const start: Line = { cos: nx, sin: ny, rho: from.x * nx + from.y * ny, angle: 0 }
    let line = fit(points) ?? start
    // Fingers, shadows and creases are far off the line: fit again without them.
    for (const limit of [2, 1]) line = fit(points.filter((p) => Math.abs(p.x * line.cos + p.y * line.sin - line.rho) < limit)) ?? line
    return Math.abs(line.cos * nx + line.sin * ny) > 0.97 ? line : start
  })
  const corners = fitted.map((line, k) => cross(fitted[(k + 3) % 4], line))
  const [a, b, c, d] = corners
  if (!a || !b || !c || !d) return quad
  const next: Quad = [a, b, c, d]
  const near = next.every((p, i) => Math.hypot(p.x - quad[i].x, p.y - quad[i].y) < 14)
  const clamp = (p: Point): Point => ({ x: Math.max(0, Math.min(g.width, p.x)), y: Math.max(0, Math.min(g.height, p.y)) })
  const result = near && isConvex(next) ? next : quad
  return [clamp(result[0]), clamp(result[1]), clamp(result[2]), clamp(result[3])]
}

/** Strength of the edge across the direction (nx, ny), between pixels. Samples sit in pixel centres. */
function sample(g: Gradients, x: number, y: number, nx: number, ny: number): number {
  const x0 = Math.floor(x)
  const y0 = Math.floor(y)
  if (x0 < 0 || y0 < 0 || x0 >= g.width - 1 || y0 >= g.height - 1) return 0
  const fx = x - x0
  const fy = y - y0
  const at = (i: number) => g.gx[i] * nx + g.gy[i] * ny
  const i = y0 * g.width + x0
  return Math.abs((at(i) * (1 - fx) + at(i + 1) * fx) * (1 - fy) + (at(i + g.width) * (1 - fx) + at(i + g.width + 1) * fx) * fy)
}

/** Total least squares: works for upright lines too. */
function fit(points: Point[]): Line | null {
  if (points.length < 8) return null
  const mx = points.reduce((s, p) => s + p.x, 0) / points.length
  const my = points.reduce((s, p) => s + p.y, 0) / points.length
  let xx = 0
  let yy = 0
  let xy = 0
  for (const p of points) {
    xx += (p.x - mx) ** 2
    yy += (p.y - my) ** 2
    xy += (p.x - mx) * (p.y - my)
  }
  const along = Math.atan2(2 * xy, xx - yy) / 2
  const cos = -Math.sin(along)
  const sin = Math.cos(along)
  return { cos, sin, rho: mx * cos + my * sin, angle: 0 }
}
