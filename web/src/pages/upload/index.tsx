import { useQuery } from '@tanstack/react-query'
import { getRouteApi, Link } from '@tanstack/react-router'
import { CameraIcon, CheckIcon, CircleAlertIcon, ClockIcon, CopyIcon, FileIcon, FilePlus2Icon, ImageIcon, MailIcon, XIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type DragEvent, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries } from '@/api'
import { useMe } from '@/app/session'
import { useUnsaved } from '@/app/unsaved'
import { DocumentBadges, TenantLabel } from '@/components/document'
import { UploadOptions, useUploadChoice } from '@/components/document/upload-options'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { useIsWide, useOnline } from '@/lib/store'
import { clearFinishedUploads, enqueueUploads, removeUpload, retryUpload, takeIncoming, useUploads, type Incoming, type UploadItem, type UploadSource } from '@/lib/upload'
import { Banner, Button, Card, IconButton, Page, Progress, Section, Spinner, toast, toastError } from '@/ui'

const route = getRouteApi('/app/upload')
const ACCEPT = '.pdf,image/*,.eml,message/rfc822,.xml,.docx,.xlsx,.odt,.ods,.txt'

type Staged = { id: number; file: File; source: UploadSource }
let serial = 0

/** Reading a batch removes it, and effects may run twice: everybody gets the same answer. */
const batches = new Map<string, Promise<Incoming | undefined>>()
const readOnce = (id: string) => {
  const known = batches.get(id) ?? takeIncoming(id)
  batches.set(id, known)
  return known
}

export function UploadPage() {
  const { t } = useTranslation('upload')
  const wide = useIsWide()
  const { incoming } = route.useSearch()
  const navigate = route.useNavigate()
  const choice = useUploadChoice()
  const [staged, setStaged] = useState<Staged[]>([])
  const [lost, setLost] = useState(false)
  const [busy, setBusy] = useState(false)
  const picker = useRef<HTMLInputElement>(null)

  useUnsaved(staged.length > 0)

  const add = useCallback((from: Iterable<File>, source: UploadSource = 'upload') => {
    // Copied at once: the list of an input is live, and empty by the time the state changes.
    const files = [...from]
    setLost(false)
    setStaged((s) => {
      // The same file picked twice is one file.
      const known = new Set(s.map((x) => `${x.file.name}/${x.file.size}/${x.file.lastModified}`))
      return [...s, ...files.filter((f) => !known.has(`${f.name}/${f.size}/${f.lastModified}`)).map((file) => ({ id: ++serial, file, source }))]
    })
  }, [])

  // Files from the share sheet of the phone, or dropped on another page.
  useEffect(() => {
    if (!incoming) return
    let gone = false
    void (incoming === 'failed' ? Promise.resolve(undefined) : readOnce(incoming))
      .catch(() => undefined)
      .then((batch) => {
        if (gone) return
        batches.delete(incoming)
        if (batch?.files.length) add(batch.files, batch.source)
        else setLost(true)
        void navigate({ search: {}, replace: true })
      })
    return () => {
      gone = true
    }
  }, [incoming, add, navigate])

  useEffect(() => {
    const paste = (e: ClipboardEvent) => {
      const files = [...(e.clipboardData?.files ?? [])]
      if (!files.length) return
      e.preventDefault()
      add(files)
    }
    document.addEventListener('paste', paste)
    return () => document.removeEventListener('paste', paste)
  }, [add])

  const send = async () => {
    setBusy(true)
    try {
      for (const source of new Set(staged.map((s) => s.source))) await enqueueUploads(staged.filter((s) => s.source === source).map((s) => s.file), { ...choice.value, source })
      setStaged([])
    } catch (err) {
      toastError(err)
    } finally {
      setBusy(false)
    }
  }
  const pick = () => picker.current?.click()

  return (
    <Page title={t('title')} width="text">
      <input
        ref={picker}
        type="file"
        multiple
        accept={ACCEPT}
        className="hidden"
        aria-hidden
        tabIndex={-1}
        onChange={(e) => {
          add(e.target.files ?? [])
          // So that choosing the same file again fires once more.
          e.target.value = ''
        }}
      />
      {lost && <Banner tone="warn" className="mb-4">{t('lost')}</Banner>}
      {staged.length === 0 ? (
        <DropArea onFiles={add}>
          <FilePlus2Icon aria-hidden className="size-10 text-fox-text max-md:hidden" strokeWidth={1.5} />
          {wide && <p className="text-lg font-semibold">{t('drop')}</p>}
          <div className="flex flex-wrap justify-center gap-2 max-md:w-full max-md:flex-col">
            <Button variant="primary" size={wide ? 'md' : 'lg'} icon={wide ? undefined : <FilePlus2Icon />} onClick={pick}>{t('choose')}</Button>
            <Button size={wide ? 'md' : 'lg'} asChild><Link to="/camera"><CameraIcon aria-hidden />{t('camera')}</Link></Button>
          </div>
          <p className="max-w-sm text-sm text-ink-2">{t('types')}</p>
        </DropArea>
      ) : (
        <DropArea onFiles={add} filled>
          <ul className="divide-y divide-line">
            {staged.map((s) => <StagedRow key={s.id} file={s.file} onRemove={() => setStaged((x) => x.filter((y) => y.id !== s.id))} />)}
          </ul>
          <div className="border-t border-line pt-3"><Button size="sm" variant="quiet" className="-ml-3" icon={<FilePlus2Icon />} onClick={pick}>{t('more')}</Button></div>
          <UploadOptions choice={choice} count={staged.length} className="mt-4 border-t border-line pt-5" />
          <div className="mt-5 flex justify-end gap-2">
            <Button variant="quiet" onClick={() => setStaged([])}>{t('cancel')}</Button>
            <Button variant="primary" className="max-md:flex-1" busy={busy} onClick={() => void send()}>{t('send', { count: staged.length })}</Button>
          </div>
        </DropArea>
      )}
      <Queue />
    </Page>
  )
}

/** Handles drops itself, so the shell does not carry the files around. */
function DropArea({ onFiles, filled, children }: { onFiles: (files: File[]) => void; filled?: boolean; children: ReactNode }) {
  const { t } = useTranslation('upload')
  const [over, setOver] = useState(false)
  const drop = (e: DragEvent) => {
    e.preventDefault()
    setOver(false)
    // Folders arrive as unreadable files.
    const items = [...e.dataTransfer.items]
    const folders = new Set(items.flatMap((i, n) => (i.webkitGetAsEntry()?.isDirectory ? [n] : [])))
    if (folders.size) toast({ title: t('folder'), tone: 'error' })
    const files = [...e.dataTransfer.files].filter((_, n) => !folders.has(n))
    if (files.length) onFiles(files)
  }
  const props = {
    onDragOver: (e: DragEvent) => { e.preventDefault(); setOver(true) },
    onDragLeave: () => setOver(false),
    onDrop: drop,
  }
  if (filled) return <Card {...props} className={cn('p-4 md:p-6', over && 'outline-2 outline-fox')}>{children}</Card>
  return (
    <div {...props} className={cn('flex flex-col items-center gap-4 text-center transition-colors duration-150 md:rounded-lg md:border-2 md:border-dashed md:px-6 md:py-14', over ? 'md:border-fox md:bg-fox-soft' : 'md:border-line-strong/50')}>{children}</div>
  )
}

function StagedRow({ file, onRemove }: { file: File; onRemove: () => void }) {
  const { t } = useTranslation('upload')
  const format = useFormat()
  const Icon = file.type.startsWith('image/') ? ImageIcon : /\.eml$/i.test(file.name) || file.type === 'message/rfc822' ? MailIcon : FileIcon
  return (
    <li className="flex min-h-14 items-center gap-3 py-1.5">
      <Icon aria-hidden className="size-5 shrink-0 text-ink-2" />
      <span className="min-w-0 flex-1 text-sm">
        <span className="block truncate font-semibold">{file.name}</span>
        <span className="num text-ink-2">{format.bytes(file.size)}</span>
      </span>
      <IconButton label={t('removeNamed', { name: file.name })} onClick={onRemove}><XIcon /></IconButton>
    </li>
  )
}

function Queue() {
  const { t } = useTranslation('upload')
  const items = useUploads()
  const online = useOnline()
  if (!items.length) return null
  const finished = items.filter((i) => i.state === 'done').length
  const open = items.filter((i) => i.state === 'waiting' || i.state === 'sending').length
  // Newest first, but what needs attention comes before it.
  const sorted = [...items].sort((a, b) => Number(b.state === 'failed') - Number(a.state === 'failed') || b.createdAt - a.createdAt)
  return (
    <Section
      className="mt-10"
      title={open ? t('queue.running') : t('queue.done')}
      action={finished > 0 && !open && <Button size="sm" variant="quiet" className="-mt-1 -mr-3" onClick={clearFinishedUploads}>{t('queue.clear')}</Button>}
    >
      {open > 0 && (
        <div className="flex items-center gap-3">
          <Progress value={(finished / (finished + open)) * 100} label={t('queue.running')} className="flex-1" />
          <span className="num text-sm text-ink-2" role="status">{t('queue.progress', { done: finished, all: finished + open })}</span>
        </div>
      )}
      {open > 0 && !online && <p className="text-sm text-ink-2">{t('queue.offline')}</p>}
      <ul className="-mt-1 divide-y divide-line">{sorted.map((i) => <QueueRow key={i.id} item={i} online={online} />)}</ul>
    </Section>
  )
}

function QueueRow({ item, online }: { item: UploadItem; online: boolean }) {
  const { t, i18n } = useTranslation('upload')
  const { tenants } = useMe()
  const format = useFormat()
  const id = item.documentId
  // The live events refresh this, so the row follows the document until it is read.
  const { data: doc } = useQuery({ ...queries.document(id ?? ''), enabled: Boolean(id) })
  const owner = tenants.find((x) => x.id === item.tenantId)
  const code = item.error ?? 'unknown'
  const reason = i18n.exists(`errors:${code}`) ? t(`errors:${code}`) : i18n.exists(`domain:docError.${code}`) ? t(`domain:docError.${code}`) : t('errors:unknown')
  const icon = {
    waiting: <ClockIcon aria-hidden className="size-5 text-ink-2" />,
    sending: <Spinner className="size-5 text-fox-text" />,
    done: item.duplicateOf && !id ? <CopyIcon aria-hidden className="size-5 text-warn" /> : <CheckIcon aria-hidden className="size-5 text-spruce" strokeWidth={2.5} />,
    failed: <CircleAlertIcon aria-hidden className="size-5 text-danger" />,
  }[item.state]
  const target = id ?? item.duplicateOf
  return (
    <li className="flex min-h-14 items-center gap-3 py-2">
      <span className="shrink-0">{icon}</span>
      <div className="min-w-0 flex-1 text-sm">
        {target ? <Link to="/documents/$documentId" params={{ documentId: target }} className="block truncate font-semibold hover:underline">{doc?.title ?? item.filename}</Link> : <span className="block truncate font-semibold">{item.filename}</span>}
        <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-ink-2">
          {item.state === 'failed' ? <span className="text-danger">{reason}</span>
            : item.state === 'sending' ? t('state.sending')
              : item.state === 'waiting' ? t(online ? 'state.waiting' : 'state.offline')
                : item.duplicateOf && !id ? t('state.duplicate')
                  : doc?.status === 'processing' || doc?.processing?.error ? <DocumentBadges doc={doc} /> : t(doc?.status === 'filed' ? 'state.filed' : 'state.inbox')}
          {owner && tenants.length > 1 && <TenantLabel tenant={owner} />}
          {item.state !== 'done' && <span className="num">{format.bytes(item.size)}</span>}
        </span>
      </div>
      {item.state === 'failed' && <Button size="sm" onClick={() => void retryUpload(item.id).catch(toastError)}>{t('again')}</Button>}
      {(item.state === 'failed' || item.state === 'waiting') && <IconButton label={t('removeNamed', { name: item.filename })} onClick={() => void removeUpload(item.id).catch(toastError)}><XIcon /></IconButton>}
    </li>
  )
}
