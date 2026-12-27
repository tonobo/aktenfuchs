/** A PDF with one page per list of lines, readable without OCR. */
export function pdf(...pages: string[][]): Buffer {
  const objects = ['<< /Type /Catalog /Pages 2 0 R >>', `<< /Type /Pages /Count ${pages.length} /Kids [${pages.map((_, i) => `${4 + 2 * i} 0 R`).join(' ')}] >>`,
    '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>']
  for (const [i, lines] of pages.entries()) {
    const text = lines.map((l) => `(${l.replaceAll('€', '\x80').replace(/[\\()]/g, '\\$&')}) Tj T*`).join('\n')
    const stream = `BT /F1 12 Tf 18 TL 60 780 Td\n${text}\nET`
    objects.push(`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents ${5 + 2 * i} 0 R >>`)
    objects.push(`<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`)
  }
  let out = '%PDF-1.4\n'
  const offsets = objects.map((o, i) => {
    const at = out.length
    out += `${i + 1} 0 obj\n${o}\nendobj\n`
    return at
  })
  const xref = out.length
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n${offsets.map((o) => `${String(o).padStart(10, '0')} 00000 n \n`).join('')}`
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`
  return Buffer.from(out, 'latin1')
}

export const german = (days = 0) => {
  const d = new Date(Date.now() + days * 86_400_000)
  return [d.getDate(), d.getMonth() + 1, d.getFullYear()].map((n) => String(n).padStart(2, '0')).join('.')
}

/** An invoice of an invented company. Its name also makes the document unique. */
export const invoice = (company: string, ...more: string[]) =>
  [company, 'Am Teich 3, 04999 Lindental', '', 'Mara Winterfeld', 'Lindenhof 7, 04999 Lindental', '', 'Rechnung', 'Rechnungsnummer: R-4711', `Datum: ${german()}`, '',
    'Reparatur am Gartentor', 'Gesamtbetrag 119,00 €', `Zahlbar bis zum ${german(20)}`, ...more]

/** A word that no other document has. */
export const word = () => {
  const letters = 'bdfgklmnprstvw'
  const vowels = 'aeiou'
  const pick = (s: string) => s[Math.floor(Math.random() * s.length)]
  const w = Array.from({ length: 4 }, () => `${pick(letters)}${pick(vowels)}`).join('')
  return w[0]!.toUpperCase() + w.slice(1)
}
