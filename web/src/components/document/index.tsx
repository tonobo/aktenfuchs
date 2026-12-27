import { FileTextIcon, FileWarningIcon, HourglassIcon, MailIcon, ReceiptTextIcon, UsersIcon } from 'lucide-react'
import { useQuery } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { contentUrl, queries, type Category, type Document, type Tag, type Tenant } from '@/api'
import { useMe } from '@/app/session'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Badge, Chip, Spinner } from '@/ui'

/** Colour of a tenant. People the user knows only through shares get a neutral one. */
export function useTenantColor(tenantId: string): string {
  return useMe().tenants.find((t) => t.id === tenantId)?.color ?? 'var(--c-line-strong)'
}

/** The owner's colour as a small index tab in front of the name. */
export function TenantLabel({ tenant, className }: { tenant: Pick<Tenant, 'id' | 'name'>; className?: string }) {
  const color = useTenantColor(tenant.id)
  return (
    <span className={cn('inline-flex max-w-full min-w-0 items-center gap-1.5', className)}>
      <span aria-hidden className="h-3.5 w-1.5 shrink-0 rounded-[2px]" style={{ background: color }} />
      <span className="truncate">{tenant.name}</span>
    </span>
  )
}

/** What stands on the sheet of a file without pages to show. */
function BlankSheet({ doc }: { doc: ThumbDoc }) {
  const Icon = doc.processing?.error && !isWaiting(doc) ? FileWarningIcon : doc.hasEInvoice ? ReceiptTextIcon : doc.mime === 'message/rfc822' ? MailIcon : FileTextIcon
  // Above the middle, because some places show only the upper part.
  return <span className="absolute inset-x-0 top-[24%] grid place-items-center text-[#69736d]"><Icon className="h-auto w-[36%] max-w-16" strokeWidth={1.25} /></span>
}

type ThumbDoc = Pick<Document, 'id' | 'tenantId' | 'status' | 'pageCount' | 'processing' | 'mime' | 'hasEInvoice'>

/** The server draws pictures of PDFs and photos only. Asking for others would be a 404 each time. */
const hasPicture = (doc: ThumbDoc) => doc.pageCount > 0 && (doc.mime === 'application/pdf' || doc.mime.startsWith('image/'))

const thumbSizes = { sm: 'w-11', md: 'w-16', lg: 'w-24', fill: 'w-full' }

/**
 * First page as a sheet of paper with the owner's index tab on its edge.
 * Decorative: the title next to it says what it is.
 */
export function DocumentThumb({ doc, size = 'md', className }: { doc: ThumbDoc; size?: keyof typeof thumbSizes; className?: string }) {
  const color = useTenantColor(doc.tenantId)
  const [broken, setBroken] = useState(false)
  const busy = doc.status === 'processing'
  return (
    <span aria-hidden className={cn('relative block shrink-0', thumbSizes[size], className)}>
      <span className="absolute top-[10%] -left-1 h-[22%] max-h-10 w-2 rounded-l-[3px]" style={{ background: color }} />
      <span className="relative grid aspect-[1/1.32] place-items-center overflow-hidden rounded-[0.25rem] bg-white shadow-card ring-1 ring-black/8 dark:brightness-90">
        {busy ? (
          <span className="text-[#69736d]"><Spinner /></span>
        ) : broken || !hasPicture(doc) ? <BlankSheet doc={doc} /> : (
          <img src={contentUrl(doc.id, 'thumbnail')} alt="" loading="lazy" decoding="async" draggable={false} onError={() => setBroken(true)} className="size-full object-cover object-top" />
        )}
      </span>
    </span>
  )
}

/** Name of a category: built-in ones are translated, own ones stay as typed. */
export function useCategoryName(): (c: Pick<Category, 'key' | 'name'>) => string {
  const { t, i18n } = useTranslation('domain')
  return (c) => (c.key && i18n.exists(`domain:category.${c.key}`) ? t(`category.${c.key}`) : c.name)
}

export function CategoryLabel({ category }: { category: Pick<Category, 'key' | 'name'> }) {
  return <>{useCategoryName()(category)}</>
}

/** With whom each tag shares. Filing never confirms such a suggestion, a person does. */
export function useTagShares(enabled = true): (tag: Tag) => string[] {
  const { data } = useQuery({ ...queries.shares(), enabled })
  return (tag) => (data?.items ?? []).filter((s) => s.subject === 'tag' && s.subjectId === tag.id).map((s) => s.targetName)
}

export function TagChip({ tag, suggested, onPick, onRemove }: { tag: Tag; suggested?: boolean; onPick?: () => void; onRemove?: () => void }) {
  const { t } = useTranslation('domain')
  const { list } = useFormat()
  const names = useTagShares(suggested)(tag)
  const shares = suggested && names.length > 0 ? t('tagShares', { names: list(names) }) : undefined
  return (
    <Chip color={tag.color} icon={shares && <UsersIcon />} title={shares} suggested={suggested} onPick={onPick} pickLabel={t('tagTake', { name: tag.name })} onRemove={onRemove}>
      {tag.name}{shares && !onPick && <span className="sr-only"> ({shares})</span>}
    </Chip>
  )
}

/** Always visible where a document is shown: it explains why chat and suggestions leave it out. */
export function NoAiBadge() {
  const { t } = useTranslation('domain')
  return <Badge icon={<NoAiIcon />} title={t('noAiHint')}>{t('noAi')}</Badge>
}

export function NoAiIcon({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 24 24" aria-hidden className={className} fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      <path d="M14.3 9.7 12 3l-2.3 6.7L3 12l6.7 2.3L12 21l2.3-6.7L21 12z" opacity="0.55" />
      <path d="M4 4l16 16" strokeWidth="2.5" />
    </svg>
  )
}

/** Problems after which a document can still be read. */
const INCOMPLETE = new Set(['ai_unavailable', 'ocr_failed', 'pages_left', 'processing_failed', 'left_encrypted', 'left_limit', 'left_broken', 'left_unsupported', 'left_office'])

/** Waits for the permission or the next month, and goes on by itself. Without the permission it is all documents, so no badge says it. */
const WAITS = new Set(['ai_cap', 'ai_not_allowed', 'ai_own'])
export const isWaiting = (doc: Pick<Document, 'processing'>) => WAITS.has(doc.processing?.error ?? '')

/** Shares, missing AI, processing, problems: everything unusual about a document, nothing else. */
export function DocumentBadges({ doc, className }: { doc: Document; className?: string }) {
  const { t, i18n } = useTranslation('domain')
  const { list } = useFormat()
  const code = doc.processing?.error
  const step = doc.processing?.step ?? 'unknown'
  const targets = [...new Set(doc.access.sharedVia.map((s) => s.targetName))]
  const badges: ReactNode[] = [
    // Readable, but something is missing: a hint, not an alarm.
    WAITS.has(code ?? '') ? code !== 'ai_not_allowed' && <Badge key="error" icon={<HourglassIcon />}>{t('docError.ai_cap')}</Badge>
      : code && INCOMPLETE.has(code) ? <Badge key="error" tone="warn">{t(`docError.${code}`)}</Badge>
      : code && <Badge key="error" tone="danger" icon={<FileWarningIcon />}>{t(i18n.exists(`domain:docError.${code}`) ? `docError.${code}` : 'docError.unknown')}</Badge>,
    doc.status === 'processing' && !code && <Badge key="step" tone="fox" icon={<Spinner />}>{t(i18n.exists(`domain:step.${step}`) ? `step.${step}` : 'step.unknown')}</Badge>,
    doc.missingAttachment && <Badge key="missing" tone="warn">{t('missingAttachment')}</Badge>,
    doc.duplicateOf && <Badge key="dup" tone="warn">{t('duplicate')}</Badge>,
    doc.aiPolicy === 'none' && <NoAiBadge key="noai" />,
    !doc.access.owner && <Badge key="by" tone="spruce" icon={<UsersIcon />}>{t('sharedBy', { name: doc.tenantName })}</Badge>,
    doc.access.owner && targets.length > 0 && <Badge key="with" tone="spruce" icon={<UsersIcon />}>{t('sharedWith', { names: list(targets) })}</Badge>,
    doc.hasEInvoice && <Badge key="einvoice" icon={<ReceiptTextIcon />}>{t('eInvoice')}</Badge>,
  ].filter(Boolean)
  return badges.length ? <span className={cn('flex flex-wrap gap-1.5', className)}>{badges}</span> : null
}

/** The gross amount, or nothing. */
export function DocumentAmount({ doc, className }: { doc: Pick<Document, 'facts'>; className?: string }) {
  const { money } = useFormat()
  const fact = doc.facts.find((f) => f.key === 'gross')
  return fact ? <span className={cn('num font-semibold whitespace-nowrap', className)}>{money(fact.value, fact.currency)}</span> : null
}

/** "Stadtwerke Falkenbrück · 12. Nov." */
export function DocumentByline({ doc, className }: { doc: Pick<Document, 'correspondent' | 'docDate'>; className?: string }) {
  const { t } = useTranslation('domain')
  const { dateShort } = useFormat()
  return (
    <span className={cn('flex min-w-0 text-sm text-ink-2', className)}>
      <span className="truncate">{doc.correspondent?.name ?? t('noSender')}</span>
      {/* A long sender is cut off, the date never. */}
      <span className="shrink-0 whitespace-pre"> · {doc.docDate ? dateShort(doc.docDate) : t('noDate')}</span>
    </span>
  )
}
