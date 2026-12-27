import { useMutation } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, type DuplicatePaper, type DuplicateProposal } from '@/api'
import { useFormat } from '@/lib/format'
import { Badge, Button, Card, toast, toastError, toastUndo } from '@/ui'
import { Owner, Sheet, useRefresh } from './parts'

const FIELDS = ['date', 'correspondent', 'amount', 'number', 'pages'] as const

/** Two documents that seem to be the same paper. The person decides, and which one stays in front. */
export function Duplicate({ pair }: { pair: DuplicateProposal }) {
  const { t } = useTranslation('tidy')
  const { t: domain } = useTranslation('domain')
  const format = useFormat()
  const refresh = useRefresh()
  const [main, setMain] = useState(pair.documents[0].id)
  const undo = useMutation({ mutationFn: (copy: string) => api.documents.separate(copy), onError: toastError, onSettled: refresh })
  const merge = useMutation({
    mutationFn: () => api.duplicates.merge(pair.id, main),
    onSuccess: ({ copyId }) => void toastUndo(t('twice.merged'), () => undo.mutate(copyId)),
    onError: toastError,
    onSettled: refresh,
  })
  const refuse = useMutation({
    mutationFn: () => api.duplicates.refuse(pair.id),
    onSuccess: () => void toast({ title: t('twice.refused') }),
    onError: toastError,
    onSettled: refresh,
  })
  const busy = merge.isPending || refuse.isPending
  const shown = (d: DuplicatePaper, field: (typeof FIELDS)[number]) => {
    switch (field) {
      case 'date': return d.date ? format.date(d.date) : ''
      case 'amount': return d.amount ? format.money(d.amount, d.currency || 'EUR') : ''
      case 'pages': return String(d.pageCount)
      default: return d[field]
    }
  }
  const [a, b] = pair.documents
  const rows = FIELDS.map((field) => ({ field, a: shown(a, field), b: shown(b, field) })).filter((r) => r.a || r.b)
  const same = rows.filter((r) => r.a === r.b)
  const other = rows.filter((r) => r.a !== r.b)
  const only = pair.documents.some((d) => d.only.length > 0)
  return (
    <Card className="p-4">
      <Owner id={pair.tenantId} />
      <fieldset>
        <legend className="sr-only">{t('twice.choose')}</legend>
        <div className="grid grid-cols-2 gap-4 pt-1 pb-3">
          {pair.documents.map((d) => (
            <div key={d.id} className="flex min-w-0 flex-col gap-2">
              <Link to="/documents/$documentId" params={{ documentId: d.id }} className="block hover:underline">
                <Sheet part={d} tenantId={pair.tenantId} size="lg" />
                <span className="mt-2 line-clamp-2 text-sm font-semibold break-words">{d.title}</span>
              </Link>
              <p className="text-sm text-ink-2">{t('twice.came', { source: domain(`source.${d.source}`), date: format.date(d.addedAt) })}</p>
              <span className="flex flex-wrap gap-1.5">
                <Badge>{t(d.digital ? 'twice.digital' : 'twice.scan')}</Badge>
                {d.hasEInvoice && <Badge>{domain('eInvoice')}</Badge>}
              </span>
              <label className="mt-auto flex min-h-11 cursor-pointer items-center gap-2 text-sm">
                <input type="radio" name={`main-${pair.id}`} aria-label={t('twice.frontNamed', { title: d.title })} checked={main === d.id} disabled={busy} onChange={() => setMain(d.id)} className="size-5 shrink-0 accent-fox" />
                {t('twice.front')}
              </label>
            </div>
          ))}
        </div>
      </fieldset>
      {same.length > 0 && (
        <p className="mb-2 text-sm"><span className="font-semibold">{t('twice.same')}</span> {same.map((r) => `${t(`twice.field.${r.field}`)} ${r.a}`).join(' · ')}</p>
      )}
      {other.length > 0 && (
        <dl className="mb-2 text-sm">
          <dt className="font-semibold">{t('twice.differs')}</dt>
          {other.map((r) => <dd key={r.field}>{t(`twice.field.${r.field}`)}: {r.a || t('twice.unknown')} / {r.b || t('twice.unknown')}</dd>)}
        </dl>
      )}
      {only && (
        <details className="mb-2 text-sm">
          <summary className="min-h-11 cursor-pointer py-2.5 font-semibold sm:min-h-0">{t('twice.words')}</summary>
          <div className="grid grid-cols-2 gap-4 text-ink-2">{pair.documents.map((d) => <p key={d.id} className="break-words">{d.only.join(', ') || t('twice.nothing')}</p>)}</div>
        </details>
      )}
      {pair.mixed && <p className="mb-3 text-sm text-ink-2">{t('twice.mixed')}</p>}
      <div className="mt-3 flex flex-wrap gap-2">
        <Button variant="primary" busy={merge.isPending} disabled={busy} onClick={() => merge.mutate()}>{t('twice.merge')}</Button>
        <Button busy={refuse.isPending} disabled={busy} onClick={() => refuse.mutate()}>{t('twice.refuse')}</Button>
      </div>
    </Card>
  )
}
