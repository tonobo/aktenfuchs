import { randomId } from '@/lib/id'
import { detectQuad } from './scan/detect'
import { enhance, type Look } from './scan/enhance'
import { pdfOf } from './scan/pdf'
import { fullQuad, scaleQuad, type Quad } from './scan/raster'
import { pageSize, warp } from './scan/warp'

/** The browser side of scanning: canvases, blobs and files. */

export type Shot = { blob: Blob; url: string; width: number; height: number }
export type ScanPage = { id: string; photo: Shot; quad: Quad; found: boolean; look: Look; sheet: Shot }

/** Photos larger than this only cost memory; phones run out of it quickly. */
const PHOTO = 3200
/** An A4 page with 200 dpi. */
const SHEET = 2339
const LOOKOUT = 480

type Source = HTMLVideoElement | HTMLCanvasElement | ImageBitmap
const sizeOf = (s: Source) => (s instanceof HTMLVideoElement ? { width: s.videoWidth, height: s.videoHeight } : { width: s.width, height: s.height })

function draw(source: Source, longest: number, reuse?: HTMLCanvasElement) {
  const { width, height } = sizeOf(source)
  const scale = Math.min(1, longest / Math.max(width, height))
  const canvas = reuse ?? document.createElement('canvas')
  canvas.width = Math.max(1, Math.round(width * scale))
  canvas.height = Math.max(1, Math.round(height * scale))
  const ctx = canvas.getContext('2d', { willReadFrequently: true })
  if (!ctx) throw new Error('no canvas')
  ctx.imageSmoothingQuality = 'high'
  ctx.drawImage(source, 0, 0, canvas.width, canvas.height)
  return { canvas, ctx, scale }
}

async function shotOf(canvas: HTMLCanvasElement, quality: number): Promise<Shot> {
  const blob = await new Promise<Blob>((resolve, reject) => canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('no picture'))), 'image/jpeg', quality))
  const shot = { blob, url: URL.createObjectURL(blob), width: canvas.width, height: canvas.height }
  // Safari keeps the memory of a canvas until it is empty.
  canvas.width = canvas.height = 0
  return shot
}

/** The sheet in a picture, in pixels of that picture. */
export function findSheet(source: Source, longest = LOOKOUT, reuse?: HTMLCanvasElement): Quad | null {
  const { canvas, ctx, scale } = draw(source, longest, reuse)
  const quad = detectQuad(ctx.getImageData(0, 0, canvas.width, canvas.height))
  return quad && scaleQuad(quad, 1 / scale)
}

export async function pageFrom(source: Source): Promise<ScanPage> {
  const { canvas } = draw(source, PHOTO)
  const quad = findSheet(canvas)
  const corners = quad ?? fullQuad(canvas)
  const sheet = await flatten(canvas, corners, 'color')
  return { id: randomId(), photo: await shotOf(canvas, 0.92), quad: corners, found: quad !== null, look: 'color', sheet }
}

/** Turned upright as the camera meant it. Throws for files the browser cannot show. */
export const pageFromFile = async (file: Blob) => {
  const bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' })
  try {
    return await pageFrom(bitmap)
  } finally {
    bitmap.close()
  }
}

/** Makes the page again with other corners or another look. */
export async function redo(page: ScanPage, quad: Quad, look: Look): Promise<ScanPage> {
  const bitmap = await createImageBitmap(page.photo.blob)
  try {
    const sheet = await flatten(bitmap, quad, look)
    URL.revokeObjectURL(page.sheet.url)
    return { ...page, quad, look, sheet }
  } finally {
    bitmap.close()
  }
}

async function flatten(source: Source, quad: Quad, look: Look): Promise<Shot> {
  const size = pageSize(quad, sizeOf(source), SHEET)
  // Let the browser shrink first, or fine print would flicker away between the samples.
  const longest = Math.max(sizeOf(source).width, sizeOf(source).height)
  const { canvas, ctx, scale } = draw(source, longest * Math.min(1, (1.4 * Math.max(size.width, size.height)) / Math.max(1, sideOf(quad))))
  const flat = warp(ctx.getImageData(0, 0, canvas.width, canvas.height), scaleQuad(quad, scale), size.width, size.height)
  enhance(flat, look)
  canvas.width = size.width
  canvas.height = size.height
  ctx.putImageData(new ImageData(flat.data, flat.width, flat.height), 0, 0)
  return shotOf(canvas, look === 'photo' ? 0.9 : 0.82)
}

const sideOf = (q: Quad) => Math.max(...q.map((p, i) => Math.hypot(p.x - q[(i + 1) % 4].x, p.y - q[(i + 1) % 4].y)))

export const discard = (page: ScanPage) => {
  URL.revokeObjectURL(page.photo.url)
  URL.revokeObjectURL(page.sheet.url)
}

export async function pdfFrom(pages: ScanPage[], name: string): Promise<File> {
  const parts = await Promise.all(pages.map(async ({ sheet }) => ({ jpeg: new Uint8Array(await sheet.blob.arrayBuffer()), width: sheet.width, height: sheet.height })))
  return new File([pdfOf(parts)], name, { type: 'application/pdf', lastModified: Date.now() })
}
