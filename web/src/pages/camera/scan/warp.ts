import { distance, raster, type Point, type Quad, type Raster } from './raster'

/** 3×3 matrix by rows, the last entry is 1. */
export type Homography = [number, number, number, number, number, number, number, number]

/** The projection that takes each `from` corner to its `to` corner. */
export function homography(from: Quad, to: Quad): Homography {
  const rows = from.flatMap(({ x, y }, i) => {
    const { x: u, y: v } = to[i]
    return [[x, y, 1, 0, 0, 0, -x * u, -y * u, u], [0, 0, 0, x, y, 1, -x * v, -y * v, v]]
  })
  // Gauss-Jordan with pivoting.
  for (let c = 0; c < 8; c++) {
    let pivot = c
    for (let r = c + 1; r < 8; r++) if (Math.abs(rows[r][c]) > Math.abs(rows[pivot][c])) pivot = r
    const row = rows[pivot]
    rows[pivot] = rows[c]!
    rows[c] = row
    const head = row[c]
    if (Math.abs(head) < 1e-9) throw new Error('The corners do not form a quadrilateral')
    for (let k = c; k < 9; k++) row[k] /= head
    for (let r = 0; r < 8; r++) {
      const other = rows[r]
      const factor = other[c]
      if (r === c || factor === 0) continue
      for (let k = c; k < 9; k++) other[k] -= factor * row[k]
    }
  }
  return rows.map((r) => r[8]) as Homography
}

export function project(h: Homography, { x, y }: Point): Point {
  const w = h[6] * x + h[7] * y + 1
  return { x: (h[0] * x + h[1] * y + h[2]) / w, y: (h[3] * x + h[4] * y + h[5]) / w }
}

const A4 = Math.SQRT2

type Vector = [number, number, number]
const crossed = (a: Vector, b: Vector): Vector => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]]
const dot = (a: Vector, b: Vector) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2]

/**
 * Width by height of the sheet itself. Its sides in the picture are not enough:
 * seen from an angle a sheet looks shorter than it is. The way its sides
 * converge tells the angle, if the middle of the photo is where the lens looked
 * (Zhang and He, "Whiteboard scanning and image enhancement").
 */
export function aspectOf(quad: Quad, photo: { width: number; height: number }): number {
  const long = Math.max(photo.width, photo.height)
  // In units of the longer side, so the numbers stay close to 1.
  const [tl, tr, br, bl] = quad.map((p): Vector => [(p.x - photo.width / 2) / long, (p.y - photo.height / 2) / long, 1])
  const across = crossed(tl, br)
  const k2 = dot(across, bl) / dot(crossed(tr, br), bl)
  const k3 = dot(across, tr) / dot(crossed(bl, br), tr)
  const n2: Vector = [k2 * tr[0] - tl[0], k2 * tr[1] - tl[1], k2 - 1]
  const n3: Vector = [k3 * bl[0] - tl[0], k3 * bl[1] - tl[1], k3 - 1]
  let focal2 = -(n2[0] * n3[0] + n2[1] * n3[1]) / (n2[2] * n3[2])
  // Sides that are nearly parallel say nothing about the lens. Then it is the usual one of a phone.
  if (!(focal2 > 0.45 ** 2 && focal2 < 2.5 ** 2)) focal2 = 0.75 ** 2
  const length = (n: Vector) => Math.sqrt((n[0] ** 2 + n[1] ** 2) / focal2 + n[2] ** 2)
  return length(n2) / length(n3)
}

/** Size of the flattened page: as many pixels as the photo has for it, and exactly A4 when it nearly is. */
export function pageSize(quad: Quad, photo: { width: number; height: number }, longest: number): { width: number; height: number } {
  const [a, b, c, d] = quad
  let aspect = aspectOf(quad, photo)
  const ratio = Math.max(aspect, 1 / aspect)
  if (Math.abs(ratio / A4 - 1) < 0.08) aspect = aspect < 1 ? 1 / A4 : A4
  const w = Math.max(distance(a, b), distance(d, c), 1)
  const h = Math.max(distance(b, c), distance(a, d), 1)
  const width = Math.max(w, h * aspect)
  const height = width / aspect
  const scale = Math.min(1, longest / Math.max(width, height))
  return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) }
}

/** Flattens the quadrilateral to a rectangle, with bilinear sampling. */
export function warp(src: Raster, quad: Quad, width: number, height: number): Raster {
  const out = raster(width, height)
  const h = homography([{ x: 0, y: 0 }, { x: width, y: 0 }, { x: width, y: height }, { x: 0, y: height }], quad)
  const { data, width: sw, height: sh } = src
  let o = 0
  for (let y = 0; y < height; y++) {
    const v = y + 0.5
    for (let x = 0; x < width; x++, o += 4) {
      const u = x + 0.5
      const w = h[6] * u + h[7] * v + 1
      const px = Math.max(0, Math.min(sw - 1, (h[0] * u + h[1] * v + h[2]) / w - 0.5))
      const py = Math.max(0, Math.min(sh - 1, (h[3] * u + h[4] * v + h[5]) / w - 0.5))
      const x0 = px | 0
      const y0 = py | 0
      const fx = px - x0
      const fy = py - y0
      const i = (y0 * sw + x0) * 4
      const right = x0 < sw - 1 ? 4 : 0
      const down = y0 < sh - 1 ? sw * 4 : 0
      for (let c = 0; c < 3; c++) {
        const top = data[i + c] * (1 - fx) + data[i + right + c] * fx
        const bottom = data[i + down + c] * (1 - fx) + data[i + down + right + c] * fx
        out.data[o + c] = top * (1 - fy) + bottom * fy
      }
      out.data[o + 3] = 255
    }
  }
  return out
}
