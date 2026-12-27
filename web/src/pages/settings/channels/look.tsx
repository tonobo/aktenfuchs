import { useQuery } from '@tanstack/react-query'
import { DownloadIcon, FileTextIcon, ImageIcon } from 'lucide-react'
import { lazy, Suspense, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { mailFileUrl, queries, type ListedMail, type MailLook } from '@/api'
import type { PdfHandle } from '@/components/document/viewer/pdf-view'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Button, buttonClass, Dialog, Skeleton } from '@/ui'
import { Loaded } from '../parts'

const PdfView = lazy(() => import('@/components/document/viewer/pdf-view').then((m) => ({ default: m.PdfView })))

/** A listed mail with its text and files, straight from the mailbox. Nothing is imported. */
export function LookAtMail({ channel, mail, onClose, footer }: { channel: string; mail: ListedMail; onClose: () => void; footer: ReactNode }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const look = useQuery(queries.mailLook(channel, mail.key))
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} size="lg" title={mail.subject || t('mailbox.noSubject')} description={`${mail.senderName || mail.sender} · ${fmt.date(mail.sentAt.slice(0, 10))}`} footer={footer}>
      <Loaded query={look} rows={5}>{(data) => <Content channel={channel} mail={mail} look={data} />}</Loaded>
    </Dialog>
  )
}

function Content({ channel, mail, look }: { channel: string; mail: ListedMail; look: MailLook }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const [shown, setShown] = useState<number | null>(null)
  const file = shown === null ? undefined : look.files[shown]
  return (
    <div className="space-y-4">
      {look.files.length > 0 && (
        <ul className="flex flex-wrap gap-2">
          {look.files.map((f, n) => (
            <li key={n} className="max-w-full">
              {f.show ? (
                <Button size="sm" aria-pressed={shown === n} className="max-w-full" onClick={() => setShown(shown === n ? null : n)}>
                  {f.show === 'pdf' ? <FileTextIcon aria-hidden /> : <ImageIcon aria-hidden />}<span className="truncate">{f.name}</span>
                </Button>
              ) : (
                <a href={mailFileUrl(channel, mail.key, n)} download={f.name} className={cn(buttonClass({ size: 'sm' }), 'max-w-full')}>
                  <DownloadIcon aria-hidden /><span className="truncate">{f.name}</span><span className="shrink-0 text-ink-2">{fmt.bytes(f.size)}</span>
                </a>
              )}
            </li>
          ))}
        </ul>
      )}
      {file?.show === 'image' && <img key={shown} src={mailFileUrl(channel, mail.key, shown!)} alt={file.name} className="mx-auto max-w-full bg-white shadow-card" />}
      {file?.show === 'pdf' && <Pdf key={shown} url={mailFileUrl(channel, mail.key, shown!)} />}
      <p className="text-sm whitespace-pre-wrap wrap-anywhere">{look.text || <span className="text-ink-2">{t('choose.look.empty')}</span>}</p>
    </div>
  )
}

function Pdf({ url }: { url: string }) {
  const view = useRef<PdfHandle>(null)
  const [zoom, setZoom] = useState(1)
  return (
    <div className="flex h-[60dvh] flex-col overflow-hidden rounded-md border border-line">
      <Suspense fallback={<Skeleton className="m-4 flex-1" />}>
        <PdfView ref={view} url={url} terms={[]} zoom={zoom} onZoom={setZoom} onState={() => {}} className="min-h-0 flex-1" />
      </Suspense>
    </div>
  )
}
