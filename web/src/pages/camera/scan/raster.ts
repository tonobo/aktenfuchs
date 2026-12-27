/** Pixels as in `ImageData`, but usable without a browser. */
export type Raster = { width: number; height: number; data: Uint8ClampedArray<ArrayBuffer> }
export type Point = { x: number; y: number }
/** Top left, top right, bottom right, bottom left, as seen on the finished page. */
export type Quad = [Point, Point, Point, Point]

export const raster = (width: number, height: number): Raster => ({ width, height, data: new Uint8ClampedArray(width * height * 4) })

export const fullQuad = ({ width, height }: { width: number; height: number }): Quad => [{ x: 0, y: 0 }, { x: width, y: 0 }, { x: width, y: height }, { x: 0, y: height }]

export const mapQuad = (q: Quad, fn: (p: Point) => Point): Quad => [fn(q[0]), fn(q[1]), fn(q[2]), fn(q[3])]
export const scaleQuad = (q: Quad, by: number) => mapQuad(q, (p) => ({ x: p.x * by, y: p.y * by }))

/** Turns the finished page: another corner becomes the top left one. */
export const turnQuad = ([a, b, c, d]: Quad): Quad => [d, a, b, c]

/** True when the corners go round once without a dent. Everything else cannot be flattened. */
export function isConvex(q: Quad, minimum = 1): boolean {
  return q.every((a, i) => {
    const b = q[(i + 1) % 4]
    const c = q[(i + 2) % 4]
    return (b.x - a.x) * (c.y - b.y) - (b.y - a.y) * (c.x - b.x) > minimum
  })
}

export function areaOf(q: Quad): number {
  return Math.abs(q.reduce((sum, a, i) => {
    const b = q[(i + 1) % 4]
    return sum + a.x * b.y - b.x * a.y
  }, 0)) / 2
}

export const distance = (a: Point, b: Point) => Math.hypot(a.x - b.x, a.y - b.y)
