import { DownloadIcon, FileDownIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { contentUrl, type DocumentDetail } from '@/api'

export type DownloadItem = { kind: 'archive' | 'original'; label: string; icon: ReactNode; href: string }

/**
 * The files a person can take along, the best one first: without a password if the
 * original has one. Our version is only listed if it is another file. `label` is a
 * key of the texts of `document`.
 */
export function downloadsOf(doc: Pick<DocumentDetail, 'id' | 'files'>): DownloadItem[] {
  const own = doc.files.some((f) => f.role === 'archive' && f.own)
  const protection = own ? doc.files.find((f) => f.role === 'original')?.protection : undefined
  const texts = protection ? `file.${protection}` : 'file'
  const original: DownloadItem = { kind: 'original', label: own ? `${texts}.original` : 'downloadOriginal', icon: <DownloadIcon aria-hidden />, href: contentUrl(doc.id, 'original', { download: true }) }
  if (!own) return [original]
  // Of a document whose pages were changed others do not get the original: it has what the owner took out.
  if (!doc.files.some((f) => f.role === 'original')) return [{ kind: 'archive', label: 'file.newest', icon: <DownloadIcon aria-hidden />, href: contentUrl(doc.id, 'archive', { download: true }) }]
  const made: DownloadItem = { kind: 'archive', label: `${texts}.own`, icon: <FileDownIcon aria-hidden />, href: contentUrl(doc.id, 'archive', { download: true }) }
  return protection ? [made, original] : [original, made]
}
