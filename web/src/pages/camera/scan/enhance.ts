import type { Raster } from './raster'

export type Look = 'color' | 'grey' | 'photo'

/**
 * Makes the paper white and evens out shadows: each pixel is compared with the
 * brightness of the paper around it. `photo` leaves the picture as it is.
 */
export function enhance(img: Raster, look: Look): void {
  if (look === 'photo') return
  const { width, height, data } = img
  const cell = Math.max(16, Math.round(Math.max(width, height) / 40))
  const cols = Math.ceil(width / cell)
  const rows = Math.ceil(height / cell)
  const paper = smooth(paperBrightness(img, cell, cols, rows), cols, rows)
  // Between "ink" and "paper", as shares of the brightness of the paper.
  const black = 0.22
  const white = 0.9
  for (let y = 0; y < height; y++) {
    const gy = Math.max(0, Math.min(rows - 1, (y + 0.5) / cell - 0.5))
    const r0 = gy | 0
    const r1 = Math.min(rows - 1, r0 + 1)
    const fy = gy - r0
    for (let x = 0; x < width; x++) {
      const gx = Math.max(0, Math.min(cols - 1, (x + 0.5) / cell - 0.5))
      const c0 = gx | 0
      const c1 = Math.min(cols - 1, c0 + 1)
      const fx = gx - c0
      const local = (paper[r0 * cols + c0] * (1 - fx) + paper[r0 * cols + c1] * fx) * (1 - fy) + (paper[r1 * cols + c0] * (1 - fx) + paper[r1 * cols + c1] * fx) * fy
      const i = (y * width + x) * 4
      const scale = 255 / (local * (white - black))
      const shift = (255 * black) / (white - black)
      if (look === 'grey') {
        const v = luminance(data, i) * scale - shift
        data[i] = data[i + 1] = data[i + 2] = v
      } else {
        for (let c = 0; c < 3; c++) data[i + c] = data[i + c] * scale - shift
      }
    }
  }
}

const luminance = (d: Uint8ClampedArray, i: number) => 0.299 * d[i] + 0.587 * d[i + 1] + 0.114 * d[i + 2]

/** The bright end of each cell. Cells without paper (a photo, a dark box) take over from their neighbours. */
function paperBrightness(img: Raster, cell: number, cols: number, rows: number): Float32Array {
  const out = new Float32Array(cols * rows)
  const histogram = new Uint32Array(256)
  const step = Math.max(1, cell >> 4)
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      histogram.fill(0)
      let n = 0
      for (let y = r * cell; y < Math.min(img.height, (r + 1) * cell); y += step) {
        for (let x = c * cell; x < Math.min(img.width, (c + 1) * cell); x += step) {
          histogram[luminance(img.data, (y * img.width + x) * 4) | 0]++
          n++
        }
      }
      let v = 255
      for (let seen = histogram[v]; seen < n * 0.15 && v > 0; seen += histogram[v]) v--
      out[r * cols + c] = v
    }
  }
  const bright = Float32Array.from(out).sort()[Math.floor(out.length * 0.8)] ?? 255
  const floor = Math.max(40, bright * 0.45)
  const dark = (v: number) => v < floor
  for (let round = 0; round < cols + rows && out.some(dark); round++) {
    const before = Float32Array.from(out)
    let changed = false
    for (let i = 0; i < out.length; i++) {
      if (!dark(before[i])) continue
      const near = neighbours(i, cols, rows).map((k) => before[k]).filter((v) => !dark(v))
      if (!near.length) continue
      out[i] = near.reduce((a, b) => a + b) / near.length
      changed = true
    }
    if (!changed) break
  }
  return out.map((v) => (dark(v) ? Math.max(floor, 1) : v))
}

function neighbours(i: number, cols: number, rows: number): number[] {
  const x = i % cols
  const y = (i - x) / cols
  return [x > 0 ? i - 1 : -1, x < cols - 1 ? i + 1 : -1, y > 0 ? i - cols : -1, y < rows - 1 ? i + cols : -1].filter((k) => k >= 0)
}

const smooth = (cells: Float32Array, cols: number, rows: number) =>
  cells.map((v, i) => {
    const near = neighbours(i, cols, rows)
    return (v * 2 + near.reduce((s, k) => s + cells[k], 0)) / (2 + near.length)
  })
