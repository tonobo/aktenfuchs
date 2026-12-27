import './older-browsers'
// The other build needs far newer browsers.
import { getDocument, GlobalWorkerOptions, TextLayer, type PDFDocumentLoadingTask, type PDFDocumentProxy, type PDFPageProxy } from 'pdfjs-dist/legacy/build/pdf.mjs'
import workerUrl from './pdf-worker?worker&url'

// The library is large: import this file only from code that is loaded on demand.
GlobalWorkerOptions.workerSrc = workerUrl

export { TextLayer, type PDFDocumentProxy, type PDFPageProxy }

/**
 * Files that some PDFs need while they are drawn: decoders for scans (JBIG2, JPEG 2000)
 * and stand-ins for fonts that are not embedded. Each one is loaded only when a page asks
 * for it. The character maps for East Asian fonts are left out: 170 files for a case that
 * these documents hardly have.
 */
const files = import.meta.glob<string>(['/node_modules/pdfjs-dist/wasm/*.wasm', '!**/quickjs*', '/node_modules/pdfjs-dist/standard_fonts/*.{pfb,ttf}'], { query: '?url', import: 'default', eager: true })
const byName = new Map(Object.entries(files).map(([path, url]) => [path.replace(/^.*\//, ''), url]))

class BundledFiles {
  async fetch({ filename }: { kind: string; filename: string }): Promise<Uint8Array> {
    const url = byName.get(filename)
    if (!url) throw new Error(`not part of the app: ${filename}`)
    const res = await fetch(url)
    if (!res.ok) throw new Error(`${res.status} for ${filename}`)
    return new Uint8Array(await res.arrayBuffer())
  }
}

export function openPdf(url: string): PDFDocumentLoadingTask {
  return getDocument({
    url,
    BinaryDataFactory: BundledFiles,
    useWorkerFetch: false,
    useSystemFonts: false,
    // Only names: BundledFiles ignores them, but without a value pdf.js does not ask at all.
    standardFontDataUrl: '/pdf-fonts/',
    wasmUrl: '/pdf-wasm/',
    // PDFs come from strangers: no scripts, no forms that run something.
    enableXfa: false,
  })
}

/** Safari on phones gives up on larger canvases, and nobody sees the difference. */
const MAX_PIXELS = 12_000_000
const MAX_RATIO = 3

/** Draws a page into a new canvas that is `width` CSS pixels wide. */
export function drawPage(page: PDFPageProxy, width: number, rotate = 0) {
  const base = page.getViewport({ scale: 1, rotation: (page.rotate + rotate) % 360 })
  const scale = width / base.width
  const height = base.height * scale
  const ratio = Math.min(globalThis.devicePixelRatio || 1, MAX_RATIO, Math.sqrt(MAX_PIXELS / (width * height)))
  const viewport = page.getViewport({ scale: scale * ratio, rotation: base.rotation })
  const canvas = document.createElement('canvas')
  canvas.width = Math.floor(viewport.width)
  canvas.height = Math.floor(viewport.height)
  const task = page.render({ canvas, viewport })
  return { canvas, task, viewport: page.getViewport({ scale, rotation: base.rotation }) }
}
