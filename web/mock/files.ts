import type { Document } from '../src/api/types'

/** One A4 layout feeds the thumbnail, the PDF, the text layer and the search snippets. */
type Item =
  | { t: 'text'; x: number; y: number; size: number; bold?: boolean; text: string; color?: string; right?: boolean }
  | { t: 'rect'; x: number; y: number; w: number; h: number; color: string }

const W = 595
const H = 842
const INK = '#26302c'
const SOFT = '#6d7671'

export type Letter = { accent: string; body: string[]; rows?: [string, string][] }

const money = (v: string, lang: string) =>
  Number(v).toLocaleString(lang === 'en' ? 'en-GB' : 'de-DE', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
const day = (v: string, lang: string) =>
  new Date(v + 'T12:00:00Z').toLocaleDateString(lang === 'en' ? 'en-GB' : 'de-DE', { day: '2-digit', month: '2-digit', year: 'numeric' })

function layout(doc: Document, letter: Letter, page: number): Item[] {
  const lang = doc.lang ?? 'de'
  const sender = doc.correspondent?.name ?? doc.source.from ?? doc.title
  const items: Item[] = []
  const fact = (key: string) => doc.facts.find((f) => f.key === key)?.value
  const footer: Item[] = [
    { t: 'rect', x: 64, y: 776, w: 467, h: 0.8, color: '#cfd3d0' },
    { t: 'text', x: 64, y: 794, size: 8, text: `${sender} · Beispielweg 1 · 00000 Musterstadt · post@example.org`, color: SOFT },
    { t: 'text', x: 531, y: 794, size: 8, text: `${page}/${doc.pageCount}`, color: SOFT, right: true },
  ]
  if (page === 1) {
    items.push({ t: 'rect', x: 64, y: 56, w: 26, h: 26, color: letter.accent })
    items.push({ t: 'text', x: 100, y: 76, size: 17, bold: true, text: sender })
    items.push({ t: 'text', x: 64, y: 132, size: 8, text: `${sender}, Beispielweg 1, 00000 Musterstadt`, color: SOFT })
    items.push({ t: 'text', x: 64, y: 152, size: 11, text: doc.tenantName })
    items.push({ t: 'text', x: 64, y: 167, size: 11, text: 'Ahornallee 12' })
    items.push({ t: 'text', x: 64, y: 182, size: 11, text: '00000 Musterstadt' })
    if (doc.docDate) items.push({ t: 'text', x: 531, y: 182, size: 11, text: day(doc.docDate, lang), right: true })
    items.push({ t: 'text', x: 64, y: 252, size: 16, bold: true, text: doc.title })
    let y = 284
    const nr = fact('invoice_number')
    if (nr) {
      items.push({ t: 'text', x: 64, y, size: 10, text: `${lang === 'en' ? 'Invoice number' : 'Rechnungsnummer'}: ${nr}`, color: SOFT })
      y += 26
    }
    for (const line of letter.body) {
      for (const part of wrap(line, 84)) {
        items.push({ t: 'text', x: 64, y, size: 11, text: part })
        y += 17
      }
      y += 8
    }
    y += 10
    for (const [label, value] of letter.rows ?? []) {
      items.push({ t: 'text', x: 64, y, size: 11, text: label })
      items.push({ t: 'text', x: 531, y, size: 11, text: value, right: true })
      items.push({ t: 'rect', x: 64, y: y + 7, w: 467, h: 0.6, color: '#dfe2df' })
      y += 24
    }
    const gross = fact('gross')
    if (gross) {
      items.push({ t: 'rect', x: 64, y: y - 4, w: 467, h: 30, color: '#eef0ec' })
      items.push({ t: 'text', x: 76, y: y + 16, size: 12, bold: true, text: lang === 'en' ? 'Total' : 'Gesamtbetrag' })
      items.push({ t: 'text', x: 519, y: y + 16, size: 12, bold: true, text: `${money(gross, lang)} EUR`, right: true })
      y += 52
    }
    const due = fact('due_date')
    if (due) {
      const label = lang === 'en' ? 'Please pay by' : 'Bitte überweisen Sie bis zum'
      items.push({ t: 'text', x: 64, y, size: 11, text: `${label} ${day(due, lang)}.` })
      y += 17
    }
    const iban = fact('iban')
    if (iban) items.push({ t: 'text', x: 64, y, size: 11, text: `IBAN ${iban.replace(/(.{4})/g, '$1 ').trim()}` })
  } else {
    items.push({ t: 'text', x: 64, y: 76, size: 13, bold: true, text: `${doc.title} (${lang === 'en' ? 'page' : 'Seite'} ${page})` })
    let y = 116
    for (let n = 1; n <= 8; n++) {
      const text =
        lang === 'en'
          ? `Section ${page}.${n}: These terms apply to the agreement named on page 1. Changes require written form. Notices sent by e-mail are accepted.`
          : `Abschnitt ${page}.${n}: Diese Bedingungen gelten für die auf Seite 1 genannte Vereinbarung. Änderungen bedürfen der Textform. Mitteilungen per E-Mail genügen.`
      for (const part of wrap(text, 84)) {
        items.push({ t: 'text', x: 64, y, size: 11, text: part })
        y += 17
      }
      y += 14
    }
  }
  return [...items, ...footer]
}

function wrap(s: string, max: number): string[] {
  const lines: string[] = []
  let line = ''
  for (const word of s.split(' ')) {
    if (line && line.length + word.length + 1 > max) {
      lines.push(line)
      line = word
    } else line = line ? `${line} ${word}` : word
  }
  return line ? [...lines, line] : lines
}

export function pageText(doc: Document, letter: Letter, page: number): string {
  return layout(doc, letter, page)
    .filter((i) => i.t === 'text')
    .map((i) => i.text)
    .join('\n')
}

const esc = (s: string) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')

export function thumbnail(doc: Document, letter: Letter): string {
  const body = layout(doc, letter, 1)
    .map((i) =>
      i.t === 'rect'
        ? `<rect x="${i.x}" y="${i.y}" width="${i.w}" height="${i.h}" fill="${i.color}"/>`
        : `<text x="${i.x}" y="${i.y}" font-size="${i.size}"${i.bold ? ' font-weight="700"' : ''}${i.right ? ' text-anchor="end"' : ''} fill="${i.color ?? INK}">${esc(i.text)}</text>`,
    )
    .join('')
  // Camera pictures get a slightly grey, uneven paper so the list shows some variety.
  const photo = doc.source.kind === 'camera'
  const paper = photo ? '<rect width="595" height="842" fill="#e9e6dd"/><path d="M0 0h595v842z" fill="#dcd8cc" opacity=".5"/>' : '<rect width="595" height="842" fill="#fff"/>'
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${W} ${H}" width="${W}" height="${H}" font-family="Helvetica,Arial,sans-serif">${paper}${body}</svg>`
}

/** A page after rotating and deleting: which one it was, and how far it is turned. */
export type Sheet = { page: number; rotate: number }

/** A small but valid PDF 1.4 with a real text layer in Helvetica. */
export function pdf(doc: Document, letter: Letter, changed?: Sheet[]): Uint8Array<ArrayBuffer> {
  const objects: string[] = []
  const sheets = changed ?? Array.from({ length: Math.max(1, doc.pageCount) }, (_, i): Sheet => ({ page: i + 1, rotate: 0 }))
  const pages = sheets.length
  const kids = Array.from({ length: pages }, (_, i) => `${5 + i * 2} 0 R`).join(' ')
  objects.push('<< /Type /Catalog /Pages 2 0 R >>')
  objects.push(`<< /Type /Pages /Count ${pages} /Kids [${kids}] >>`)
  objects.push('<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>')
  objects.push('<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>')
  for (const [i, sheet] of sheets.entries()) {
    const stream = layout(doc, letter, sheet.page).map(draw).join('\n')
    objects.push(
      `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 ${W} ${H}] /Rotate ${sheet.rotate} /Resources << /Font << /F1 3 0 R /F2 4 0 R >> >> /Contents ${6 + i * 2} 0 R >>`,
    )
    objects.push(`<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`)
  }
  let out = '%PDF-1.4\n'
  const offsets = objects.map((body, i) => {
    const at = out.length
    out += `${i + 1} 0 obj\n${body}\nendobj\n`
    return at
  })
  const xref = out.length
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`
  out += offsets.map((o) => `${String(o).padStart(10, '0')} 00000 n \n`).join('')
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`
  return Uint8Array.from(out, (c) => c.charCodeAt(0))
}

function draw(i: Item): string {
  const rgb = (hex: string) =>
    [1, 3, 5].map((n) => (parseInt(hex.slice(n, n + 2), 16) / 255).toFixed(3)).join(' ')
  if (i.t === 'rect') return `${rgb(i.color)} rg ${i.x} ${H - i.y - i.h} ${i.w} ${i.h} re f`
  const text = [...i.text]
    .map((c) => (c === '€' ? '\x80' : c === '–' ? '\x96' : c === '„' ? '\x84' : c === '“' ? '\x93' : c.charCodeAt(0) > 255 ? '?' : c))
    .join('')
  const x = i.right ? i.x - width(text, i.size, i.bold) : i.x
  return `BT ${rgb(i.color ?? INK)} rg /${i.bold ? 'F2' : 'F1'} ${i.size} Tf ${x.toFixed(1)} ${H - i.y} Td (${text.replace(/[\\()]/g, '\\$&')}) Tj ET`
}

/** Rough Helvetica advance widths, enough to right-align numbers and dates. */
function width(s: string, size: number, bold = false): number {
  let units = 0
  for (const c of s) units += /[0-9]/.test(c) ? 556 : /[.,:/ ]/.test(c) ? 278 : /[A-Z]/.test(c) ? 700 : 540
  return (units / 1000) * size * (bold ? 1.03 : 1)
}

export function renderedHtml(doc: Document, letter: Letter): string {
  const rows = doc.facts.map((f) => `<tr><th>${esc(f.key)}</th><td>${esc(f.value)} ${f.currency ?? ''}</td></tr>`).join('')
  const mail = doc.source.from ? `<p><b>Von:</b> ${esc(doc.source.from)}<br><b>Betreff:</b> ${esc(doc.source.subject ?? '')}</p><hr>` : ''
  return `<!doctype html><html lang="${doc.lang ?? 'de'}"><meta charset="utf-8"><title>${esc(doc.title)}</title><style>body{font:15px/1.5 Helvetica,Arial,sans-serif;color:${INK};margin:32px;max-width:640px}th{text-align:left;padding:6px 24px 6px 0;font-weight:400;color:${SOFT}}</style>${mail}<h1>${esc(doc.title)}</h1>${letter.body.map((b) => `<p>${esc(b)}</p>`).join('')}<table>${rows}</table></html>`
}
