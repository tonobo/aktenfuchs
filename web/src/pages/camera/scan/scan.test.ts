import { describe, expect, it } from 'vitest'
import { detectQuad } from './detect'
import { enhance } from './enhance'
import { pdfOf } from './pdf'
import { distance, fullQuad, isConvex, raster, turnQuad, type Point, type Quad, type Raster } from './raster'
import { aspectOf, homography, pageSize, project, warp } from './warp'

type Rgb = [number, number, number]

/** Repeatable noise. */
function random(seed: number) {
  let s = seed
  return () => {
    s = (s * 1103515245 + 12345) & 0x7fffffff
    return s / 0x7fffffff
  }
}

/** A sheet seen by a camera: 4×4 samples per pixel, like a real lens has soft edges. */
function scene(width: number, height: number, quad: Quad, opts: { paper?: Rgb; table?: (x: number, y: number) => Rgb; page?: (u: number, v: number) => Rgb | null; shade?: (x: number, y: number) => number; noise?: number } = {}): Raster {
  const { paper = [235, 233, 228], table = () => [92, 74, 60], page = () => null, shade = () => 1, noise = 0 } = opts
  const toPage = homography(quad, [{ x: 0, y: 0 }, { x: 1, y: 0 }, { x: 1, y: 1 }, { x: 0, y: 1 }])
  const img = raster(width, height)
  const rnd = random(7)
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width; x++) {
      const sum = [0, 0, 0]
      for (let s = 0; s < 16; s++) {
        const p = { x: x + ((s % 4) + 0.5) / 4, y: y + ((s >> 2) + 0.5) / 4 }
        const { x: u, y: v } = project(toPage, p)
        const color = u >= 0 && u <= 1 && v >= 0 && v <= 1 ? (page(u, v) ?? paper) : table(p.x, p.y)
        color.forEach((c, k) => { sum[k] += c / 16 })
      }
      const n = (rnd() - 0.5) * 2 * noise
      const light = shade(x, y)
      for (let k = 0; k < 3; k++) img.data[(y * width + x) * 4 + k] = sum[k] * light + n
      img.data[(y * width + x) * 4 + 3] = 255
    }
  }
  return img
}

/** Lines of text with ragged ends, a letterhead and a table. */
const letter = (u: number, v: number): Rgb | null => {
  if (v > 0.06 && v < 0.1 && u > 0.1 && u < 0.35) return [190, 60, 30]
  if (v > 0.3 && v < 0.6 && u > 0.1 && u < 0.6 + 0.3 * Math.abs(Math.sin(Math.floor(v * 50)))) return Math.floor(v * 50) % 2 && Math.floor(u * 90) % 4 ? [60, 60, 64] : null
  if (v > 0.68 && v < 0.8 && u > 0.1 && u < 0.9 && (v < 0.686 || v > 0.794 || u < 0.108 || u > 0.892)) return [40, 40, 40]
  return null
}

const off = (found: Quad | null, want: Quad) => (found ? Math.max(...found.map((p, i) => distance(p, want[i]))) : Infinity)

describe('detectQuad', () => {
  const straight: Quad = [{ x: 60, y: 40 }, { x: 260, y: 40 }, { x: 260, y: 323 }, { x: 60, y: 323 }]
  const tilted: Quad = [{ x: 84, y: 38 }, { x: 276, y: 74 }, { x: 226, y: 342 }, { x: 34, y: 300 }]
  const steep: Quad = [{ x: 96, y: 70 }, { x: 226, y: 66 }, { x: 292, y: 350 }, { x: 26, y: 358 }]

  it.each([['straight', straight], ['tilted', tilted], ['from a low angle', steep]])('finds a sheet that lies %s', (_, quad) => {
    expect(off(detectQuad(scene(320, 400, quad, { page: letter })), quad)).toBeLessThan(2.5)
  })

  it('copes with noise and a shadow across the sheet', () => {
    const img = scene(320, 400, tilted, { page: letter, noise: 14, shade: (x, y) => (x + y > 380 ? 0.62 : 1) })
    expect(off(detectQuad(img), tilted)).toBeLessThan(4)
  })

  it('finds white paper on a pale table', () => {
    const img = scene(320, 400, tilted, { page: letter, table: () => [214, 206, 190], noise: 3 })
    expect(off(detectQuad(img), tilted)).toBeLessThan(4)
  })

  it('is not led astray by the grain of a table', () => {
    const img = scene(320, 400, steep, { page: letter, table: (x) => (Math.floor(x / 23) % 2 ? [120, 92, 66] : [98, 74, 52]), noise: 4 })
    expect(off(detectQuad(img), steep)).toBeLessThan(4)
  })

  it('finds a wide sheet', () => {
    const wide: Quad = [{ x: 40, y: 60 }, { x: 370, y: 48 }, { x: 378, y: 262 }, { x: 30, y: 270 }]
    expect(off(detectQuad(scene(420, 320, wide, { page: letter })), wide)).toBeLessThan(2.5)
  })

  it('finds nothing where nothing is', () => {
    expect(detectQuad(scene(320, 400, [{ x: -900, y: -900 }, { x: -800, y: -900 }, { x: -800, y: -800 }, { x: -900, y: -800 }], { noise: 20 }))).toBeNull()
    expect(detectQuad(raster(320, 400))).toBeNull()
  })
})

describe('warp', () => {
  const quad: Quad = [{ x: 60, y: 30 }, { x: 250, y: 60 }, { x: 280, y: 330 }, { x: 20, y: 300 }]

  it('maps corners to corners', () => {
    const to = fullQuad({ width: 200, height: 283 })
    const h = homography(quad, to)
    quad.forEach((p, i) => expect(distance(project(h, p), to[i])).toBeLessThan(1e-6))
  })

  it('puts a mark where it is on the sheet', () => {
    const at: Point = { x: 0.7, y: 0.25 }
    const img = scene(320, 360, quad, { page: (u, v) => (Math.abs(u - at.x) < 0.05 && Math.abs(v - at.y) < 0.05 ? [200, 0, 0] : null) })
    const flat = warp(img, quad, 200, 280)
    let sx = 0, sy = 0, n = 0
    for (let y = 0; y < 280; y++) {
      for (let x = 0; x < 200; x++) {
        if (flat.data[(y * 200 + x) * 4 + 1] > 60) continue
        sx += x + 0.5
        sy += y + 0.5
        n++
      }
    }
    expect(sx / n / 200).toBeCloseTo(at.x, 1.7)
    expect(sy / n / 280).toBeCloseTo(at.y, 1.7)
    // Nothing of the table is left, not even in the corners.
    expect(flat.data[1]).toBeGreaterThan(150)
    expect(flat.data[flat.data.length - 3]).toBeGreaterThan(150)
  })

  it('keeps the picture when nothing is to be done', () => {
    const img = scene(64, 48, [{ x: 10, y: 8 }, { x: 50, y: 10 }, { x: 48, y: 40 }, { x: 12, y: 38 }], { noise: 9 })
    expect(warp(img, fullQuad(img), 64, 48).data).toEqual(img.data)
  })

  it('turns the page with its corners', () => {
    const img = raster(20, 10)
    img.data.set([255, 0, 0, 255], 0)
    const turned = warp(img, turnQuad(fullQuad(img)), 10, 20)
    // What was top left is top right after a quarter turn clockwise.
    expect(turned.data[9 * 4]).toBe(255)
  })

  it('snaps to A4 and never exceeds the limit', () => {
    const photo = { width: 1000, height: 1380 }
    expect(pageSize(fullQuad(photo), photo, 2200)).toEqual({ width: 1000, height: 1414 })
    const wide = { width: 4000, height: 1000 }
    expect(pageSize(fullQuad(wide), wide, 2000)).toEqual({ width: 2000, height: 500 })
  })

  /** A pinhole camera above a sheet that is tilted, then turned. */
  const seen = (aspect: number, tilt: number, turn: number, focal: number): Quad => {
    const corner = (u: number, v: number): Point => {
      const x = u * aspect, y = v
      const rx = x * Math.cos(turn) - y * Math.sin(turn)
      const ry = x * Math.sin(turn) + y * Math.cos(turn)
      const depth = 2.2 - ry * Math.sin(tilt)
      return { x: 1500 + (focal * 4000 * rx) / depth, y: 2000 + (focal * 4000 * ry * Math.cos(tilt)) / depth }
    }
    return [corner(-0.5, -0.5), corner(0.5, -0.5), corner(0.5, 0.5), corner(-0.5, 0.5)]
  }
  it.each([[1 / Math.SQRT2, 0.5, 0.15, 0.75], [1 / Math.SQRT2, 0.7, -0.3, 1.1], [0.4, 0.45, 0.2, 0.75], [1, 0.6, 0.4, 0.8], [1.5, 0.5, 0, 0.75], [0.7, 0, 0.2, 1]])('knows the shape %f of a sheet tilted by %f and turned by %f', (aspect, tilt, turn, focal) => {
    expect(aspectOf(seen(aspect, tilt, turn, focal), { width: 3000, height: 4000 }) / aspect).toBeCloseTo(1, 1.5)
  })

  it('knows which corners make a page', () => {
    expect(isConvex(quad)).toBe(true)
    expect(isConvex([quad[0], quad[2], quad[1], quad[3]])).toBe(false)
    expect(isConvex([quad[0], quad[1], { x: 100, y: 80 }, quad[3]])).toBe(false)
  })
})

describe('enhance', () => {
  const shaded = () => {
    const img = raster(400, 560)
    for (let y = 0; y < 560; y++) {
      for (let x = 0; x < 400; x++) {
        const light = 0.5 + (0.5 * x) / 400
        const ink = y % 40 < 6 && x % 10 < 5
        const blue = x > 300 && y > 500
        img.data.set([(ink || blue ? 50 : 220) * light, (ink ? 50 : blue ? 80 : 220) * light, (ink ? 50 : 220) * light, 255], (y * 400 + x) * 4)
      }
    }
    return img
  }
  const at = (img: Raster, x: number, y: number) => [...img.data.slice((y * img.width + x) * 4, (y * img.width + x) * 4 + 3)]

  it('makes the paper white on the dark side too, and keeps the ink dark', () => {
    const img = shaded()
    enhance(img, 'color')
    for (const x of [8, 107, 208, 387]) expect(Math.min(...at(img, x, 130))).toBeGreaterThan(245)
    for (const x of [2, 101, 202, 381]) expect(Math.max(...at(img, x, 122))).toBeLessThan(40)
  })

  it('keeps colours, or removes them', () => {
    const color = shaded()
    enhance(color, 'color')
    const [r, , b] = at(color, 388, 530)
    expect(b - r).toBeGreaterThan(80)
    const grey = shaded()
    enhance(grey, 'grey')
    expect(new Set(at(grey, 388, 530)).size).toBe(1)
  })

  it('leaves photos and black pictures alone', () => {
    const img = shaded()
    enhance(img, 'photo')
    expect(img.data).toEqual(shaded().data)
    const black = raster(100, 100)
    enhance(black, 'color')
    expect(Math.max(...black.data)).toBe(0)
  })
})

it('writes a PDF whose table points at its objects', () => {
  const jpeg = new Uint8Array([0xff, 0xd8, 0xff, 0xd9])
  const pdf = new TextDecoder('latin1').decode(pdfOf([{ jpeg, width: 1000, height: 1414 }, { jpeg, width: 800, height: 400 }]))
  expect(pdf.startsWith('%PDF-1.4')).toBe(true)
  const table = pdf.slice(Number(/startxref\n(\d+)/.exec(pdf)?.[1]))
  const offsets = [...table.matchAll(/^(\d{10}) 00000 n/gm)].map((m) => Number(m[1]))
  expect(offsets).toHaveLength(8)
  offsets.forEach((o, i) => expect(pdf.slice(o, o + 8)).toMatch(new RegExp(`^${i + 1} 0 obj`)))
  expect(pdf).toContain('/MediaBox [0 0 595.40 841.89]')
  expect(pdf).toMatch(/MediaBox \[0 0 841\.89 420\.9[45]\]/)
})
