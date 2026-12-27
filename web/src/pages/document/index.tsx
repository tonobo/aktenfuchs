import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { getRouteApi, Link, useCanGoBack, useNavigate, useRouter } from '@tanstack/react-router'
import {
  ArrowLeftIcon, ArrowRightLeftIcon, CheckIcon, CombineIcon, EllipsisIcon, MessageCircleQuestionIcon, RefreshCwIcon, RotateCwIcon, ScissorsIcon, Share2Icon, Trash2Icon,
} from 'lucide-react'
import { Dialog as RDialog } from 'radix-ui'
import { lazy, Suspense, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys, queries, type DocumentDetail } from '@/api'
import { useDocumentActions } from '@/app/document-actions'
import { useMe } from '@/app/session'
import { DocumentAmount, DocumentBadges, DocumentByline, DocumentThumb } from '@/components/document'
import { useEditDocument, useFiling, useReprocess } from '@/components/document/actions'
import { downloadsOf } from '@/components/document/downloads'
import { CategoryField, DateField, SenderField, TagsField, TitleField } from '@/components/document/fields'
import { TransactionRows } from '@/components/document/firefly'
import { FailureNotice, isUnreadable, SuggestionRows } from '@/components/document/notices'
import { GiveAwayDialog, ShareDialog } from '@/components/document/sharing'
import { Viewer } from '@/components/document/viewer/viewer'
import { useMediaQuery } from '@/lib/store'
import { Banner, Button, ConfirmDialog, Field, IconButton, Menu, MenuItem, MenuSeparator, Select, Skeleton, toast, toastError, useDocumentTitle } from '@/ui'
import { AccessSection } from './access'
import { BackgroundTabs } from './background'
import { FactsSection } from './facts'
import { Duplicates, MadeOf, PartNotice } from './stack'

// Rarely needed, and the page tools bring pdf.js with them.
const PagesDialog = lazy(() => import('./pages-dialog').then((m) => ({ default: m.PagesDialog })))
const MergeDialog = lazy(() => import('./merge-dialog').then((m) => ({ default: m.MergeDialog })))

const route = getRouteApi('/app/documents/$documentId')
type Open = 'share' | 'give' | 'pages' | 'split' | 'merge' | 'delete' | null

export function DocumentPage() {
  const { documentId } = route.useParams()
  // The error goes to the shell's page for "not found" and "offline". What has been loaded stays during
  // a bad connection, but not when the document is no longer shared.
  const { data: doc } = useQuery({ ...queries.document(documentId), throwOnError: (err, q) => q.state.data === undefined || (err instanceof ApiError && err.code === 'not_found') })
  return doc ? <Loaded key={doc.id} doc={doc} /> : <Loading />
}

function Loading() {
  return (
    <div className="px-4 pt-2 md:px-8" aria-busy>
      <Skeleton className="my-3 h-8 w-72 max-w-full" />
      <div className="mt-6 grid gap-8 lg:grid-cols-[minmax(0,1fr)_25rem]"><Skeleton className="h-[70dvh] rounded-md" /><Skeleton className="h-96 rounded-md max-lg:hidden" /></div>
    </div>
  )
}

function Loaded({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  useDocumentTitle(doc.title)
  const { page, q } = route.useSearch()
  const beside = useMediaQuery('(width >= 64rem)')
  const [open, setOpen] = useState<Open>(null)
  // Phones: a link to a page or a search hit goes straight to it.
  const [reading, setReading] = useState(!beside && Boolean(page ?? q))
  const close = (on: boolean) => !on && setOpen(null)
  const readable = doc.status !== 'processing' && !isUnreadable(doc)
  const editable = doc.access.canEdit && doc.status !== 'trashed' && doc.status !== 'part'
  const archiveVersion = doc.files.find((f) => f.role === 'archive')?.version

  return (
    <div className="w-full animate-rise px-4 pt-1 pb-10 md:px-8">
      <Header doc={doc} onOpen={setOpen} />
      <div className="grid items-start gap-8 lg:grid-cols-[minmax(0,1fr)_23rem] xl:grid-cols-[minmax(0,1fr)_26rem]">
        {beside && (
          <div className="sticky top-[calc(var(--top-h)+0.5rem)] h-[calc(100dvh-var(--top-h)-1.5rem)] min-h-96 overflow-hidden rounded-md">
            {readable ? <Viewer key={archiveVersion} doc={doc} page={page} q={q} onExpand={() => setReading(true)} className="size-full" /> : <NothingToShow doc={doc} />}
          </div>
        )}
        <div className="flex min-w-0 flex-col gap-9">
          <div className="flex flex-col gap-4 empty:hidden">
            {doc.status === 'trashed' && <TrashedNotice doc={doc} onDelete={() => setOpen('delete')} />}
            <PartNotice doc={doc} />
            <FailureNotice doc={doc} />
            {doc.duplicateOf && <Banner tone="warn" action={<Button size="sm" asChild><Link to="/documents/$documentId" params={{ documentId: doc.duplicateOf }}>{t('duplicate.open')}</Link></Button>}>{t('duplicate.text')}</Banner>}
            {doc.missingAttachment && <Banner tone="warn">{t('missingText')}</Banner>}
            {!beside && readable && <PhonePreview doc={doc} onOpen={() => setReading(true)} />}
            {editable && <SuggestionRows doc={doc} />}
            {editable && doc.access.owner && <TransactionRows documentId={doc.id} />}
          </div>
          {editable || (!doc.access.owner && doc.status !== 'trashed') ? <Details doc={doc} full={editable} /> : null}
          <FactsSection doc={editable ? doc : { ...doc, access: { ...doc.access, canEdit: false } }} />
          <AccessSection doc={editable ? doc : { ...doc, access: { ...doc.access, canEdit: false } }} onShare={() => setOpen('share')} onGive={() => setOpen('give')} />
          <MadeOf doc={doc} />
          <Duplicates doc={doc} />
          <BackgroundTabs doc={editable ? doc : { ...doc, access: { ...doc.access, canEdit: false } }} />
        </div>
      </div>

      <FullScreen title={doc.title} open={reading} onOpenChange={setReading}>
        <Viewer key={archiveVersion} doc={doc} page={page} q={q} onClose={() => setReading(false)} className="h-dvh pt-[env(safe-area-inset-top)]" />
      </FullScreen>
      <ShareDialog doc={doc} open={open === 'share'} onOpenChange={close} />
      <GiveAwayDialog doc={doc} open={open === 'give'} onOpenChange={close} />
      <DeleteDialog doc={doc} open={open === 'delete'} onOpenChange={close} />
      <Suspense>
        {(open === 'pages' || open === 'split') && <PagesDialog doc={doc} mode={open === 'pages' ? 'edit' : 'split'} open onOpenChange={close} />}
        {open === 'merge' && <MergeDialog docs={[doc]} open onOpenChange={close} />}
      </Suspense>
    </div>
  )
}

function Header({ doc, onOpen }: { doc: DocumentDetail; onOpen: (open: Open) => void }) {
  const { t } = useTranslation('document')
  const router = useRouter()
  const canGoBack = useCanGoBack()
  const navigate = useNavigate()
  const { features } = useMe()
  const file = useFiling()
  const { trash } = useDocumentActions()
  const reprocess = useReprocess(doc.id)
  const { owner, canEdit } = doc.access
  const decides = owner && canEdit
  const trashed = doc.status === 'trashed' || doc.status === 'part'
  const waiting = doc.status === 'inbox' && canEdit && !isUnreadable(doc)
  const askable = features.ai && doc.aiPolicy === 'standard' && !trashed && doc.status !== 'processing' && !isUnreadable(doc)
  const hasPages = doc.pageCount > 0 && doc.files.some((f) => f.role === 'archive')
  const home = () => void navigate({ to: doc.status === 'inbox' ? '/inbox' : '/archive' })
  return (
    <header className="flex flex-wrap items-start gap-x-4 gap-y-3 pb-5">
      <div className="flex min-w-0 flex-1 basis-80 gap-1">
        <IconButton label={t('back')} className="-ml-2.5" onClick={() => (canGoBack ? router.history.back() : home())}><ArrowLeftIcon /></IconButton>
        <div className="min-w-0 flex-1 pt-1.5">
          <h1 className="text-xl md:text-2xl">{doc.title}</h1>
          <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1.5">
            <DocumentByline doc={doc} />
            <DocumentAmount doc={doc} className="text-sm" />
            <DocumentBadges doc={doc} />
          </div>
        </div>
      </div>
      <div className="flex flex-wrap items-center gap-2 pt-0.5 max-md:w-full">
        {askable && <Button asChild className="max-md:flex-1"><Link to="/chat" search={{ documentId: doc.id }}><MessageCircleQuestionIcon aria-hidden />{t('ask')}</Link></Button>}
        {decides && !trashed && <Button className="max-md:flex-1" icon={<Share2Icon />} onClick={() => onOpen('share')}>{t('share.action')}</Button>}
        {waiting && <Button variant="primary" className="max-md:order-first max-md:w-full" icon={<CheckIcon strokeWidth={2.75} />} onClick={() => { file(doc.id); void navigate({ to: '/inbox' }) }}>{t('confirm')}</Button>}
        <Menu trigger={<IconButton label={t('more')}><EllipsisIcon /></IconButton>}>
          {downloadsOf(doc).map((f) => <MenuItem key={f.kind} asChild><a href={f.href} download>{f.icon}{t(f.label)}</a></MenuItem>)}
          {canEdit && !trashed && (
            <>
              <MenuSeparator />
              {hasPages && <MenuItem icon={<RotateCwIcon />} onSelect={() => onOpen('pages')}>{t('menu.pages')}</MenuItem>}
              {hasPages && doc.pageCount > 1 && <MenuItem icon={<ScissorsIcon />} onSelect={() => onOpen('split')}>{t('menu.split')}</MenuItem>}
              {hasPages && <MenuItem icon={<CombineIcon />} onSelect={() => onOpen('merge')}>{t('menu.merge')}</MenuItem>}
              <MenuItem icon={<RefreshCwIcon />} disabled={doc.status === 'processing'} onSelect={() => reprocess.mutate()}>{t('readAgain')}</MenuItem>
            </>
          )}
          {decides && !trashed && (
            <>
              <MenuSeparator />
              <MenuItem icon={<ArrowRightLeftIcon />} onSelect={() => onOpen('give')}>{t('menu.give')}</MenuItem>
              <MenuItem danger icon={<Trash2Icon />} onSelect={() => { trash(doc.id); home() }}>{t('menu.trash')}</MenuItem>
            </>
          )}
        </Menu>
      </div>
    </header>
  )
}

/** Recipients who may only read still have their own tags and their own category. */
function Details({ doc, full }: { doc: DocumentDetail; full: boolean }) {
  const { t } = useTranslation('document')
  const edit = useEditDocument(doc)
  return (
    <section aria-label={t('details')} className="grid grid-cols-2 gap-x-3 gap-y-4">
      {full ? (
        <>
          <TitleField doc={doc} className="col-span-2" />
          <SenderField doc={doc} className="col-span-2" />
          <DateField doc={doc} />
          <Field label={t('field.lang')}>
            <Select value={doc.lang ?? ''} onChange={(e) => edit({ lang: e.target.value === 'de' || e.target.value === 'en' ? e.target.value : null })}>
              <option value="">{t('field.langNone')}</option>
              <option value="de">{t('field.de')}</option>
              <option value="en">{t('field.en')}</option>
            </Select>
          </Field>
        </>
      ) : <p className="col-span-2 text-sm text-ink-2">{t('onlyRead', { name: doc.tenantName })}</p>}
      <CategoryField doc={doc} className="col-span-2" />
      <TagsField doc={doc} className="col-span-2" />
    </section>
  )
}

function PhonePreview({ doc, onOpen }: { doc: DocumentDetail; onOpen: () => void }) {
  const { t } = useTranslation('document')
  return (
    <button type="button" onClick={onOpen} className="relative mx-auto block w-full max-w-sm rounded-md bg-canvas px-10 pt-6 pb-0 text-left">
      <span className="block max-h-72 overflow-hidden"><DocumentThumb doc={doc} size="fill" /></span>
      <span className="absolute inset-x-0 bottom-0 flex justify-center rounded-b-md bg-linear-to-t from-canvas from-40% to-transparent pt-10 pb-4">
        <span className="rounded-full bg-ink px-4 py-2 text-sm font-semibold text-sheet shadow-lift">{doc.pageCount > 0 ? t('viewer.read', { count: doc.pageCount }) : t('viewer.open')}</span>
      </span>
    </button>
  )
}

function NothingToShow({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  return (
    <div className="grid size-full place-items-center bg-canvas p-8 text-center text-sm text-ink-2">
      <div className="flex flex-col items-center gap-5"><DocumentThumb doc={doc} size="lg" />{doc.status === 'processing' && !doc.processing?.error ? t('viewer.soon') : t('viewer.nothing')}</div>
    </div>
  )
}

function TrashedNotice({ doc, onDelete }: { doc: DocumentDetail; onDelete: () => void }) {
  const { t } = useTranslation('document')
  const { restore } = useDocumentActions()
  const mayDecide = doc.access.owner && doc.access.canEdit
  return (
    <Banner tone="warn" title={t('trashed.title')}>
      {mayDecide && (
        <div className="mt-2 flex flex-wrap gap-2">
          <Button size="sm" onClick={() => restore(doc.id)}>{t('trashed.restore')}</Button>
          <Button size="sm" variant="quiet" className="text-danger!" onClick={onDelete}>{t('trashed.delete')}</Button>
        </div>
      )}
    </Banner>
  )
}

function DeleteDialog({ doc, open, onOpenChange }: { doc: DocumentDetail; open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const navigate = useNavigate()
  const remove = useMutation({
    mutationFn: () => api.documents.remove(doc.id, true),
    onSuccess: async () => {
      toast({ title: t('trashed.deleted'), tone: 'success' })
      await navigate({ to: '/archive' })
      client.removeQueries({ queryKey: keys.document(doc.id) })
      void client.invalidateQueries({ queryKey: keys.documentLists() })
    },
    onError: toastError,
  })
  return <ConfirmDialog open={open} onOpenChange={onOpenChange} title={t('trashed.askTitle')} description={`${t('trashed.askText', { title: doc.title })}${doc.madeOf.length ? ` ${t('trashed.askParts', { count: doc.madeOf.length })}` : ''}${doc.duplicates.length ? ` ${t('trashed.askCopies', { count: doc.duplicates.length })}` : ''}`} confirmLabel={t('trashed.delete')} busy={remove.isPending} onConfirm={() => remove.mutate()} />
}

function FullScreen({ title, open, onOpenChange, children }: { title: string; open: boolean; onOpenChange: (open: boolean) => void; children: ReactNode }) {
  return (
    <RDialog.Root open={open} onOpenChange={onOpenChange}>
      <RDialog.Portal>
        <RDialog.Content aria-describedby={undefined} className="fixed inset-0 z-50 animate-fade bg-canvas outline-none data-[state=closed]:animate-leave">
          <RDialog.Title className="sr-only">{title}</RDialog.Title>
          {children}
        </RDialog.Content>
      </RDialog.Portal>
    </RDialog.Root>
  )
}
