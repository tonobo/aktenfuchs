import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ArrowUpRightIcon, CheckIcon, Trash2Icon } from 'lucide-react'
import { useEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type Document } from '@/api'
import { DocumentAmount, DocumentBadges, DocumentByline, DocumentThumb, TagChip, TenantLabel } from '@/components/document'
import { AmountField, AmountKindField, CategoryField, DateField, SenderField, TagsField, TitleField, UnsureHint } from '@/components/document/fields'
import { amountKind, hasAmount } from '@/components/document/values'
import { FailureNotice, isUnreadable, SuggestionRows } from '@/components/document/notices'
import { useMe } from '@/app/session'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Banner, Button, Card, IconButton } from '@/ui'
import { Swipe } from './swipe'

export type CardActions = { onOpen: () => void; onFile: () => void; onTrash: () => void; onNext?: () => void }

/** Closed: one look and one tap. Open: everything that was recognised, ready to be corrected. */
export function InboxCard({ doc, active, scroll, preview, onOpen, onFile, onTrash, onNext }: CardActions & { doc: Document; active: boolean; scroll: boolean; preview: boolean }) {
  const ref = useRef<HTMLLIElement>(null)
  useEffect(() => {
    if (!active || !scroll) return
    // The card before leaves the list a moment later, which moves this one.
    const timer = setTimeout(() => {
      const card = ref.current
      // A card that does not fit starts at its title, not at its last buttons.
      card?.scrollIntoView({ block: card.offsetHeight > window.innerHeight - 160 ? 'start' : 'nearest', behavior: 'smooth' })
    }, 60)
    return () => clearTimeout(timer)
  }, [active, scroll])
  const unreadable = isUnreadable(doc)
  return (
    <li ref={ref} aria-current={active || undefined} className="scroll-mt-[var(--toast-room)] scroll-mb-[calc(var(--bar-h)+0.75rem)]">
      <Swipe onRight={unreadable ? undefined : onFile} onLeft={onTrash}>
        {active ? <Open doc={doc} preview={preview} unreadable={unreadable} onFile={onFile} onTrash={onTrash} onNext={onNext} /> : <Closed doc={doc} unreadable={unreadable} onOpen={onOpen} onFile={onFile} />}
      </Swipe>
    </li>
  )
}

function Closed({ doc, unreadable, onOpen, onFile }: { doc: Document; unreadable: boolean; onOpen: () => void; onFile: () => void }) {
  const { t } = useTranslation('inbox')
  return (
    // The heading is the real button; the rest of the card only makes it bigger for the pointer.
    <Card interactive className="flex cursor-pointer gap-4 py-3.5 pr-3.5 pl-5" onClick={(e) => !(e.target instanceof Element && e.target.closest('button, a')) && onOpen()}>
      <DocumentThumb doc={doc} size="sm" className="mt-0.5" />
      <div className="flex min-w-0 flex-1 flex-col gap-1.5">
        <div className="flex items-start gap-3">
          <h2 className="min-w-0 flex-1 text-base leading-snug">
            <button type="button" aria-expanded={false} onClick={onOpen} className="line-clamp-2 text-left font-semibold">{doc.title}</button>
          </h2>
          <DocumentAmount doc={doc} className="text-sm leading-snug" />
        </div>
        <DocumentByline doc={doc} />
        <div className="flex items-end gap-3">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
            <OwnerMark doc={doc} />
            <DocumentBadges doc={doc} />
            {doc.suggestedTags.map((x) => <TagChip key={x.id} tag={x} suggested />)}
          </div>
          {!unreadable && <Button size="sm" icon={<CheckIcon strokeWidth={2.75} />} aria-label={t('confirmNamed', { title: doc.title })} onClick={onFile}>{t('confirm')}</Button>}
        </div>
      </div>
    </Card>
  )
}

/** Whose document it is, if it is not the user's own. */
function OwnerMark({ doc }: { doc: Document }) {
  const { user } = useMe()
  return doc.tenantId !== user.personalTenantId ? <span className="text-xs font-medium text-ink-2"><TenantLabel tenant={{ id: doc.tenantId, name: doc.tenantName }} /></span> : null
}

function Open({ doc, preview, unreadable, onFile, onTrash, onNext }: Omit<CardActions, 'onOpen'> & { doc: Document; preview: boolean; unreadable: boolean }) {
  const { t } = useTranslation('inbox')
  // Suggestions about people are only in the detail answer, so only the open card asks for them.
  const { data: detail } = useQuery(queries.document(doc.id))
  return (
    <Card className="p-4 shadow-lift md:p-5">
      <div className={cn('flex gap-4', !preview && 'pl-1')}>
        {!preview && (
          <Link to="/documents/$documentId" params={{ documentId: doc.id }} aria-label={t('openDocument')} className="group relative block shrink-0 self-start rounded-sm">
            <DocumentThumb doc={doc} size="lg" />
            <span aria-hidden className="absolute right-1 bottom-1 grid size-7 place-items-center rounded-full bg-ink/80 text-sheet"><ArrowUpRightIcon className="size-4" /></span>
          </Link>
        )}
        <div className="flex min-w-0 flex-1 flex-col gap-2.5">
          <TitleField doc={doc} />
          <div className="flex flex-wrap items-center gap-1.5 empty:hidden">
            <OwnerMark doc={doc} />
            <DocumentBadges doc={doc} />
          </div>
          {!preview && <Extra doc={doc} className="max-md:hidden" />}
        </div>
      </div>

      <div className="mt-4 flex flex-col gap-4">
        <FailureNotice doc={doc} />
        <Hints doc={doc} />
        <div className="grid grid-cols-2 gap-x-3 gap-y-3.5">
          <SenderField doc={doc} className="max-md:col-span-2" />
          <CategoryField doc={doc} className="max-md:col-span-2" />
          <DateField doc={doc} />
          <div className="flex flex-col gap-1">
            <AmountField doc={doc} />
            <UnsureHint fact={doc.facts.find((f) => f.key === 'gross')} />
          </div>
          {hasAmount(doc) && amountKind(doc) !== 'cost' && <AmountKindField doc={doc} className="col-span-2" />}
          <TagsField doc={doc} className="col-span-2" />
        </div>
        <Extra doc={doc} className={cn(!preview && 'md:hidden')} />
        {detail && <SuggestionRows doc={detail} />}
      </div>

      {/* On phones the buttons stay in reach while the card is taller than the screen. */}
      <div className="mt-2 flex items-center gap-1 pt-3 max-md:sticky low:static max-md:bottom-[var(--bar-h)] max-md:z-10 max-md:-mx-4 max-md:-mb-4 max-md:rounded-b-md max-md:border-t max-md:border-line max-md:bg-card max-md:px-3 max-md:py-2.5">
        <IconButton label={t('trash')} onClick={onTrash}><Trash2Icon /></IconButton>
        {preview && <Button variant="quiet" asChild><Link to="/documents/$documentId" params={{ documentId: doc.id }}>{t('openDocument')}</Link></Button>}
        <span className="flex-1" />
        {onNext && <Button variant="quiet" className="max-md:hidden" onClick={onNext}>{t('later')}</Button>}
        {unreadable
          ? <Button onClick={onFile}>{t('fileAnyway')}</Button>
          : <Button variant="primary" className="min-w-28" icon={<CheckIcon strokeWidth={2.75} />} onClick={onFile}>{t('confirm')}</Button>}
      </div>
    </Card>
  )
}

function Hints({ doc }: { doc: Document }) {
  const { t } = useTranslation('inbox')
  return (
    <>
      {doc.duplicateOf && (
        <Banner tone="warn" action={<Button size="sm" asChild><Link to="/documents/$documentId" params={{ documentId: doc.duplicateOf }}>{t('duplicateOpen')}</Link></Button>}>{t('duplicateText')}</Banner>
      )}
      {doc.missingAttachment && (
        <Banner tone="warn" action={<Button size="sm" asChild><Link to="/documents/$documentId" params={{ documentId: doc.id }}>{t('missingOpen')}</Link></Button>}>{t('missingText')}</Banner>
      )}
    </>
  )
}

const EXTRA = ['due_date', 'cancel_by', 'warranty_until', 'contract_end'] as const

/** Dates that lead to a reminder: worth a glance before filing. */
function Extra({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('domain')
  const { date } = useFormat()
  const rows = EXTRA.flatMap((key): ReactNode[] => {
    const f = doc.facts.find((x) => x.key === key)
    return f ? [<li key={key} className="flex items-baseline gap-1.5">{t(`fact.${key}`)} <span className="num font-semibold text-ink">{date(f.value)}</span> <UnsureHint fact={f} /></li>] : []
  })
  return rows.length ? <ul className={cn('flex flex-wrap gap-x-5 gap-y-1 text-sm text-ink-2', className)}>{rows}</ul> : null
}

/** Still being read: visible at once, but there is nothing to decide yet. */
export function ProcessingRow({ doc }: { doc: Document }) {
  return (
    <li className="flex items-center gap-3.5 py-2.5 pl-1">
      <DocumentThumb doc={doc} size="sm" />
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-semibold">{doc.title}</p>
        <DocumentBadges doc={doc} className="mt-1" />
      </div>
    </li>
  )
}
