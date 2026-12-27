import { useBlocker, useCanGoBack, useNavigate, useRouter } from '@tanstack/react-router'
import { ArrowLeftIcon, ArrowRightIcon, CheckIcon, CropIcon, PlusIcon, RotateCwIcon, ScanSearchIcon, SquareDashedIcon, Trash2Icon, XIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMe } from '@/app/session'
import { isGuarding } from '@/app/unsaved'
import { UploadOptions, useUploadChoice } from '@/components/document/upload-options'
import { enqueueUploads } from '@/lib/upload'
import { Button, ConfirmDialog, IconButton, Segmented, toast, toastError, useDocumentTitle } from '@/ui'
import './camera.css'
import { Corners } from './corners'
import { useKept } from './kept'
import { Live } from './live'
import { discard, findSheet, pageFrom, pageFromFile, pdfFrom, redo, type ScanPage } from './pictures'
import type { Look } from './scan/enhance'
import { fullQuad, turnQuad, type Quad } from './scan/raster'

type View = { name: 'live' | 'review' } | { name: 'corners'; id: string; then: 'live' | 'review' }

/** Always dark, like every camera: the picture is what counts. */
export function CameraPage() {
  const { t } = useTranslation('camera')
  useDocumentTitle(t('title'))
  const router = useRouter()
  const navigate = useNavigate()
  const canGoBack = useCanGoBack()
  const choice = useUploadChoice()
  const [view, setView] = useState<View>({ name: 'live' })
  const [pages, setPages] = useState<ScanPage[]>([])
  const [busy, setBusy] = useState(false)
  const picker = useRef<HTMLInputElement>(null)
  const sent = useRef(false)

  const kept = useRef(pages)
  useEffect(() => { kept.current = pages }, [pages])
  // Pictures are held by their URLs until somebody lets go of them.
  useEffect(() => () => kept.current.forEach(discard), [])

  const forget = useKept(useMe().user.id, pages, useCallback((found: ScanPage[]) => {
    setPages((p) => [...found, ...p])
    setView((v) => (v.name === 'live' ? { name: 'review' } : v))
    toast({ title: t('kept', { count: found.length }) })
  }, [t]))

  const leaving = useBlocker({ shouldBlockFn: () => pages.length > 0 && !sent.current, enableBeforeUnload: () => isGuarding() && pages.length > 0 && !sent.current, withResolver: true })

  const work = async (job: () => Promise<void>) => {
    setBusy(true)
    try {
      await job()
    } catch (err) {
      toastError(err)
    } finally {
      setBusy(false)
    }
  }
  const shoot = (video: HTMLVideoElement) => void work(async () => {
    const page = await pageFrom(video)
    setPages((p) => [...p, page])
    if (!page.found) setView({ name: 'corners', id: page.id, then: 'live' })
  })
  const addFiles = (files: File[]) => void work(async () => {
    let bad = 0
    for (const file of files) {
      try {
        const page = await pageFromFile(file)
        setPages((p) => [...p, page])
        setView({ name: 'review' })
      } catch {
        bad++
      }
    }
    if (bad) toast({ title: t('unreadable', { count: bad }), tone: 'error' })
  })
  const change = (page: ScanPage, quad: Quad, look: Look) => work(async () => {
    const next = await redo(page, quad, look)
    setPages((p) => p.map((x) => (x.id === page.id ? next : x)))
  })
  const remove = (page: ScanPage) => {
    const at = pages.indexOf(page)
    const rest = pages.filter((p) => p !== page)
    setPages(rest)
    if (!rest.length) setView({ name: 'live' })
    // Undo needs the pictures. Then their memory is free again.
    toast({
      onGone: () => discard(page),
      title: t('removed', { n: at + 1 }),
      action: { label: t('undo'), onClick: () => { setPages((p) => [...p.slice(0, at), page, ...p.slice(at)]); setView({ name: 'review' }) } },
    })
  }
  const shift = (i: number, by: 1 | -1) => setPages((p) => {
    const next = [...p]
    next.splice(i + by, 0, ...next.splice(i, 1))
    return next
  })
  const send = () => void work(async () => {
    const now = new Date()
    const two = (n: number) => String(n).padStart(2, '0')
    const name = `Scan ${now.getFullYear()}-${two(now.getMonth() + 1)}-${two(now.getDate())} ${two(now.getHours())}.${two(now.getMinutes())}.pdf`
    await enqueueUploads([await pdfFrom(pages, name)], { ...choice.value, source: 'camera' })
    sent.current = true
    await forget()
    await navigate({ to: '/upload', replace: true })
  })
  const close = () => (canGoBack ? router.history.back() : void navigate({ to: '/inbox' }))
  const open = view.name === 'corners' ? pages.find((p) => p.id === view.id) : undefined

  return (
    <div data-theme="dark" className="flex h-dvh flex-col bg-canvas pt-[env(safe-area-inset-top)] text-ink">
      <input
        ref={picker}
        type="file"
        accept="image/*"
        multiple
        aria-hidden
        tabIndex={-1}
        className="hidden"
        onChange={(e) => {
          addFiles([...(e.target.files ?? [])])
          e.target.value = ''
        }}
      />
      {view.name === 'corners' && open ? (
        <CornerView
          key={open.id}
          page={open}
          busy={busy}
          onCancel={() => {
            // Straight from the shutter, "back" means: this photo was nothing.
            if (view.then === 'live') { setPages((p) => p.filter((x) => x !== open)); discard(open) }
            setView({ name: view.then })
          }}
          onDone={(quad) => void change(open, quad, open.look).then(() => setView({ name: view.then }))}
          retake={view.then === 'live'}
        />
      ) : view.name === 'review' ? (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <header className="sticky top-0 z-10 flex items-center gap-1 bg-canvas px-2 py-1.5">
            <IconButton label={t('moreShots')} onClick={() => setView({ name: 'live' })}><ArrowLeftIcon /></IconButton>
            <h1 className="flex-1 text-lg">{t('pages', { count: pages.length })}</h1>
          </header>
          <div className="mx-auto flex w-full max-w-5xl flex-col gap-8 px-4 pt-2 pb-8 md:px-8">
            <ol className="grid grid-cols-2 gap-x-4 gap-y-6 md:grid-cols-[repeat(auto-fill,minmax(13rem,1fr))]">
              {pages.map((p, i) => (
                <li key={p.id} className="flex flex-col gap-2">
                  <button type="button" aria-label={t('adjustPage', { n: i + 1 })} onClick={() => setView({ name: 'corners', id: p.id, then: 'review' })} className="grid aspect-square place-items-center rounded-md bg-sheet p-2.5">
                    <img src={p.sheet.url} alt="" className="max-h-full max-w-full object-contain shadow-lift" style={{ aspectRatio: `${p.sheet.width} / ${p.sheet.height}` }} />
                  </button>
                  <div className="flex items-center justify-between">
                    <span className="num text-sm text-ink-2">{i + 1}</span>
                    <span className="flex">
                      {pages.length > 1 && <IconButton size="sm" className="max-md:size-10" label={t('earlier', { n: i + 1 })} disabled={i === 0} onClick={() => shift(i, -1)}><ArrowLeftIcon /></IconButton>}
                      {pages.length > 1 && <IconButton size="sm" className="max-md:size-10" label={t('later', { n: i + 1 })} disabled={i === pages.length - 1} onClick={() => shift(i, 1)}><ArrowRightIcon /></IconButton>}
                      <IconButton size="sm" className="max-md:size-10" label={t('turn', { n: i + 1 })} disabled={busy} onClick={() => void change(p, turnQuad(p.quad), p.look)}><RotateCwIcon /></IconButton>
                      <IconButton size="sm" className="max-md:size-10" label={t('remove', { n: i + 1 })} onClick={() => remove(p)}><Trash2Icon /></IconButton>
                    </span>
                  </div>
                </li>
              ))}
              <li>
                <button type="button" onClick={() => setView({ name: 'live' })} className="flex aspect-square w-full flex-col items-center justify-center gap-2 rounded-md border-2 border-dashed border-line-strong text-sm font-semibold hover:bg-hover">
                  <PlusIcon aria-hidden className="size-6" />{t('another')}
                </button>
              </li>
            </ol>
            <div className="mx-auto flex w-full max-w-xl flex-col gap-6">
              <div>
                <p className="mb-2 text-sm font-semibold">{t('look.label')}</p>
                <Segmented
                  className="flex! w-full"
                  label={t('look.label')}
                  value={pages[0]?.look ?? 'color'}
                  onChange={(look) => void work(async () => {
                    // One after the other: several large photos at once are too much for a phone.
                    for (const p of pages) {
                      const next = await redo(p, p.quad, look)
                      setPages((all) => all.map((x) => (x.id === p.id ? next : x)))
                    }
                  })}
                  options={(['color', 'grey', 'photo'] as const).map((value) => ({ value, label: t(`look.${value}`) }))}
                />
              </div>
              <UploadOptions choice={choice} />
              <Button variant="primary" size="lg" block busy={busy} icon={<CheckIcon strokeWidth={2.75} />} onClick={send}>{t('send', { count: pages.length })}</Button>
            </div>
          </div>
        </div>
      ) : (
        <>
          <header className="flex items-center gap-1 px-2 py-1.5">
            <IconButton label={t('close')} onClick={close}><XIcon /></IconButton>
            <h1 className="flex-1 text-lg">{t('title')}</h1>
          </header>
          <Live enabled busy={busy} onShoot={shoot} onPick={() => picker.current?.click()}>
            {pages.length > 0 && (
              <button type="button" onClick={() => setView({ name: 'review' })} className="flex h-13 items-center gap-2 rounded-md bg-card py-1 pr-3 pl-1.5 font-semibold">
                <img src={pages[pages.length - 1].sheet.url} alt="" className="h-10 w-8 rounded-xs object-cover" />
                <span className="text-sm">{t('done', { count: pages.length })}</span>
              </button>
            )}
          </Live>
        </>
      )}
      <ConfirmDialog
        open={leaving.status === 'blocked'}
        onOpenChange={(on) => !on && leaving.reset?.()}
        title={t('leave.title')}
        description={t('leave.text', { count: pages.length })}
        confirmLabel={t('leave.confirm')}
        onConfirm={() => void forget().then(() => leaving.proceed?.())}
      />
    </div>
  )
}

function CornerView({ page, busy, retake, onCancel, onDone }: { page: ScanPage; busy: boolean; retake: boolean; onCancel: () => void; onDone: (quad: Quad) => void }) {
  const { t } = useTranslation('camera')
  const [quad, setQuad] = useState(page.quad)
  const auto = async () => {
    const bitmap = await createImageBitmap(page.photo.blob)
    // Larger than usual: here nobody waits for the next picture.
    const found = findSheet(bitmap, 720) ?? findSheet(bitmap)
    bitmap.close()
    if (found) setQuad(found)
    else toast({ title: t('notFound') })
  }
  return (
    <>
      <header className="flex items-center gap-1 px-2 py-1.5">
        <IconButton label={t(retake ? 'retake' : 'cancel')} onClick={onCancel}><XIcon /></IconButton>
        <h1 className="flex-1 text-lg">{t(retake ? 'corner.missing' : 'corner.title')}</h1>
      </header>
      <div className="min-h-0 flex-1 px-7 py-6"><Corners photo={page.photo} quad={quad} onChange={setQuad} /></div>
      <div className="flex flex-wrap items-center justify-between gap-2 px-4 pt-3 pb-[calc(1rem+env(safe-area-inset-bottom))]">
        <div className="flex gap-1">
          <Button variant="quiet" icon={<ScanSearchIcon />} onClick={() => void auto().catch(toastError)}>{t('auto')}</Button>
          <Button variant="quiet" icon={<SquareDashedIcon />} onClick={() => setQuad(fullQuad(page.photo))}>{t('whole')}</Button>
        </div>
        <Button variant="primary" className="max-md:w-full" busy={busy} icon={<CropIcon />} onClick={() => onDone(quad)}>{t('apply')}</Button>
      </div>
    </>
  )
}
