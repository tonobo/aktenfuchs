/**
 * A small QR encoder (ISO/IEC 18004): error correction M, versions 1 to 40, one
 * segment, which is alphanumeric if the text allows it and bytes otherwise.
 * It runs in the browser, so that a secret in a code is never sent anywhere.
 */

const ALPHANUMERIC = '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:'
/** By version, for level M: codewords for correction in each block, and the number of blocks. */
const EC_PER_BLOCK = [0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28]
const BLOCKS = [0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49]
const FORMAT_M = 0

const at = (list: ArrayLike<number>, i: number) => list[i] ?? 0

/** Modules that are left for data and correction. */
function rawModules(version: number): number {
  let n = (16 * version + 128) * version + 64
  if (version >= 2) {
    const align = Math.floor(version / 7) + 2
    n -= (25 * align - 10) * align - 55
    if (version >= 7) n -= 36
  }
  return n
}
const dataCodewords = (version: number) => Math.floor(rawModules(version) / 8) - at(EC_PER_BLOCK, version) * at(BLOCKS, version)

// ----- arithmetic in GF(256) -----

function times(a: number, b: number): number {
  let p = 0
  for (let i = 7; i >= 0; i--) {
    p = (p << 1) ^ ((p >>> 7) * 0x11d)
    p ^= ((b >>> i) & 1) * a
  }
  return p
}

function generator(degree: number): number[] {
  const g = Array.from<unknown, number>({ length: degree }, (_, i) => (i === degree - 1 ? 1 : 0))
  let root = 1
  for (let i = 0; i < degree; i++) {
    for (let j = 0; j < degree; j++) g[j] = times(at(g, j), root) ^ at(g, j + 1)
    root = times(root, 2)
  }
  return g
}

function correction(data: number[], gen: number[]): number[] {
  const rest = gen.map(() => 0)
  for (const b of data) {
    const factor = b ^ (rest.shift() ?? 0)
    rest.push(0)
    gen.forEach((g, i) => { rest[i] = at(rest, i) ^ times(g, factor) })
  }
  return rest
}

// ----- text to codewords -----

function encode(text: string): { version: number; codewords: number[] } {
  const plain = [...text].every((c) => ALPHANUMERIC.includes(c))
  const bytes = new TextEncoder().encode(text)
  const count = plain ? text.length : bytes.length
  const bits: number[] = []
  const put = (value: number, length: number) => {
    for (let i = length - 1; i >= 0; i--) bits.push((value >>> i) & 1)
  }
  const size = plain ? Math.floor(count / 2) * 11 + (count % 2) * 6 : count * 8
  const countBits = (v: number) => (plain ? (v < 10 ? 9 : v < 27 ? 11 : 13) : v < 10 ? 8 : 16)
  let version = 1
  while (version <= 40 && 4 + countBits(version) + size > dataCodewords(version) * 8) version++
  if (version > 40) throw new RangeError('too much for a QR code')

  put(plain ? 2 : 4, 4)
  put(count, countBits(version))
  if (plain) {
    const digit = (i: number) => ALPHANUMERIC.indexOf(text.charAt(i))
    for (let i = 0; i + 1 < count; i += 2) put(digit(i) * 45 + digit(i + 1), 11)
    if (count % 2) put(digit(count - 1), 6)
  } else bytes.forEach((b) => put(b, 8))

  const capacity = dataCodewords(version) * 8
  put(0, Math.min(4, capacity - bits.length))
  put(0, (8 - (bits.length % 8)) % 8)
  for (let pad = 0xec; bits.length < capacity; pad ^= 0xec ^ 0x11) put(pad, 8)
  const data = Array.from({ length: bits.length / 8 }, (_, i) => bits.slice(i * 8, i * 8 + 8).reduce((n, b) => (n << 1) | b, 0))

  // Cut into blocks, the last ones one longer, and take one of each in turn.
  const blocks = at(BLOCKS, version)
  const ec = at(EC_PER_BLOCK, version)
  const total = Math.floor(rawModules(version) / 8)
  const short = blocks - (total % blocks)
  const length = Math.floor(total / blocks) - ec
  const gen = generator(ec)
  let from = 0
  const parts = Array.from({ length: blocks }, (_, i) => {
    const part = data.slice(from, (from += length + (i < short ? 0 : 1)))
    return { part, ec: correction(part, gen) }
  })
  const codewords: number[] = []
  for (let i = 0; i <= length; i++) for (const p of parts) if (i < p.part.length) codewords.push(at(p.part, i))
  for (let i = 0; i < ec; i++) for (const p of parts) codewords.push(at(p.ec, i))
  return { version, codewords }
}

// ----- codewords to modules -----

const MASKS: ((x: number, y: number) => boolean)[] = [
  (x, y) => (x + y) % 2 === 0,
  (_, y) => y % 2 === 0,
  (x) => x % 3 === 0,
  (x, y) => (x + y) % 3 === 0,
  (x, y) => (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
  (x, y) => ((x * y) % 2) + ((x * y) % 3) === 0,
  (x, y) => (((x * y) % 2) + ((x * y) % 3)) % 2 === 0,
  (x, y) => (((x + y) % 2) + ((x * y) % 3)) % 2 === 0,
]

/** Remainder of a BCH code. */
function bch(value: number, poly: number, degree: number): number {
  let rest = value
  for (let i = 0; i < degree; i++) rest = (rest << 1) ^ ((rest >>> (degree - 1)) * poly)
  return rest
}

function alignment(version: number): number[] {
  if (version === 1) return []
  const n = Math.floor(version / 7) + 2
  const step = Math.floor((version * 8 + n * 3 + 5) / (n * 4 - 4)) * 2
  const list = [6]
  for (let i = 0, pos = version * 4 + 10; i < n - 1; i++, pos -= step) list.splice(1, 0, pos)
  return list
}

/** The rows of a code, true for dark. `mask` is for tests; without it the one that is easiest to read. */
export function qr(text: string, mask?: number): boolean[][] {
  const { version, codewords } = encode(text)
  const size = version * 4 + 17
  const dark = Array.from({ length: size }, () => new Array<boolean>(size).fill(false))
  const fixed = Array.from({ length: size }, () => new Array<boolean>(size).fill(false))
  const set = (x: number, y: number, on: boolean) => {
    const row = dark[y]
    const taken = fixed[y]
    if (!row || !taken || x < 0 || x >= size) return
    row[x] = on
    taken[x] = true
  }

  for (let i = 0; i < size; i++) {
    set(6, i, i % 2 === 0)
    set(i, 6, i % 2 === 0)
  }
  for (const [cx, cy] of [[3, 3], [size - 4, 3], [3, size - 4]] as const)
    for (let dy = -4; dy <= 4; dy++)
      for (let dx = -4; dx <= 4; dx++) {
        const d = Math.max(Math.abs(dx), Math.abs(dy))
        set(cx + dx, cy + dy, d !== 2 && d !== 4)
      }
  const align = alignment(version)
  const last = align.length - 1
  align.forEach((cx, i) => align.forEach((cy, j) => {
    if ((i === 0 && j === 0) || (i === 0 && j === last) || (i === last && j === 0)) return // the corners
    for (let dy = -2; dy <= 2; dy++) for (let dx = -2; dx <= 2; dx++) set(cx + dx, cy + dy, Math.max(Math.abs(dx), Math.abs(dy)) !== 1)
  }))
  const format = (m: number) => {
    const data = (FORMAT_M << 3) | m
    const bits = ((data << 10) | bch(data, 0x537, 10)) ^ 0x5412
    const bit = (i: number) => ((bits >>> i) & 1) === 1
    for (let i = 0; i <= 5; i++) set(8, i, bit(i))
    set(8, 7, bit(6))
    set(8, 8, bit(7))
    set(7, 8, bit(8))
    for (let i = 9; i < 15; i++) set(14 - i, 8, bit(i))
    for (let i = 0; i < 8; i++) set(size - 1 - i, 8, bit(i))
    for (let i = 8; i < 15; i++) set(8, size - 15 + i, bit(i))
    set(8, size - 8, true)
  }
  format(0) // takes the place; the right one comes with the mask
  if (version >= 7) {
    const bits = (version << 12) | bch(version, 0x1f25, 12)
    for (let i = 0; i < 18; i++) {
      const on = ((bits >>> i) & 1) === 1
      const a = size - 11 + (i % 3)
      const b = Math.floor(i / 3)
      set(a, b, on)
      set(b, a, on)
    }
  }

  // Data goes up and down in columns of two, from the right.
  let n = 0
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    for (let v = 0; v < size; v++)
      for (const x of [right, right - 1]) {
        const y = ((right + 1) & 2) === 0 ? size - 1 - v : v
        const row = dark[y]
        if (!row || fixed[y]?.[x] || n >= codewords.length * 8) continue
        row[x] = ((at(codewords, n >>> 3) >>> (7 - (n & 7))) & 1) === 1
        n++
      }
  }

  const masked = (m: number) => {
    format(m)
    return dark.map((row, y) => row.map((on, x) => (fixed[y]?.[x] ? on : on !== MASKS[m]?.(x, y))))
  }
  if (mask !== undefined) return masked(mask)
  return MASKS.map((_, m) => masked(m)).reduce((best, x) => (penalty(x) < penalty(best) ? x : best))
}

/** How hard a code is to read: long runs, blocks, what looks like a corner, and too much of one colour. */
function penalty(m: boolean[][]): number {
  const size = m.length
  let sum = 0
  for (const rows of [m, m.map((_, x) => m.map((row) => row[x] === true))])
    for (const row of rows) {
      const line = row.map((on) => (on ? '1' : '0')).join('')
      for (const run of line.match(/0{5,}|1{5,}/g) ?? []) sum += run.length - 2
      for (let i = 0; i + 11 <= size; i++) {
        const part = line.slice(i, i + 11)
        if (part === '10111010000' || part === '00001011101') sum += 40
      }
    }
  let dark = 0
  m.forEach((row, y) => row.forEach((on, x) => {
    if (on) dark++
    if (x + 1 < size && y + 1 < size && row[x + 1] === on && m[y + 1]?.[x] === on && m[y + 1]?.[x + 1] === on) sum += 3
  }))
  return sum + Math.floor(Math.abs(dark * 20 - size * size * 10) / (size * size)) * 10
}
