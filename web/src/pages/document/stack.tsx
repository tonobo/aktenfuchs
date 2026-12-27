import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type DocumentDetail } from '@/api'
import { Banner, Button, toast, toastError } from '@/ui'

/** A part of a stack. It cannot be changed alone. */
export function PartNotice({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  if (!doc.partOf || doc.duplicateOf) return null
  return (
    <Banner tone="info" action={<Button size="sm" asChild><Link to="/documents/$documentId" params={{ documentId: doc.partOf.id }}>{t('stack.open')}</Link></Button>}>
      {t('stack.partOf', { title: doc.partOf.title })}
    </Banner>
  )
}

/** What a document was joined from, with the way back. */
export function MadeOf({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const navigate = useNavigate()
  const apart = useMutation({
    mutationFn: () => api.documents.apart(doc.id),
    onSuccess: ({ ids }) => {
      toast({ title: t('stack.apartDone', { count: ids.length }) })
      void navigate({ to: doc.status === 'filed' ? '/archive' : '/inbox' })
    },
    onError: toastError,
    onSettled: () => {
      for (const queryKey of [keys.documents(), keys.stacks()]) void client.invalidateQueries({ queryKey })
    },
  })
  const byItself = useQuery({ ...queries.stacks(), enabled: doc.madeOf.length > 0 && doc.access.owner }).data?.joined.some((j) => j.document.id === doc.id)
  if (!doc.madeOf.length) return null
  return (
    <section aria-label={t('stack.title')}>
      <h2 className="mb-1 text-base">{t('stack.title')}</h2>
      {byItself && <p className="mb-1 text-sm text-ink-2">{t('stack.byItself')} <Link to="/tidy" className="font-semibold text-fox-text hover:underline">{t('stack.all')}</Link></p>}
      <ol className="divide-y divide-line">
        {doc.madeOf.map((p, i) => (
          <li key={p.id}>
            <Link to="/documents/$documentId" params={{ documentId: p.id }} className="flex min-h-11 items-center gap-1 text-sm hover:underline">
              <span className="num w-7 shrink-0 text-ink-2">{i + 1}.</span>
              <span className="min-w-0 flex-1 truncate font-semibold">{p.title}</span>
              <span className="num shrink-0 text-ink-2">{t('stack.pages', { count: p.pageCount })}</span>
            </Link>
          </li>
        ))}
      </ol>
      {doc.access.owner && doc.access.canEdit && doc.status !== 'part' && (
        <div className="mt-3 flex flex-col items-start gap-1.5">
          <Button size="sm" busy={apart.isPending} onClick={() => apart.mutate()}>{t('stack.apart')}</Button>
          <p className="text-sm text-ink-2">{t('stack.apartText')}</p>
        </div>
      )}
    </section>
  )
}

/** The same paper once more, behind this document. */
export function Duplicates({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const separate = useMutation({
    mutationFn: (id: string) => api.documents.separate(id),
    onSuccess: () => void toast({ title: t('duplicate.separated') }),
    onError: toastError,
    onSettled: () => {
      for (const queryKey of [keys.documents(), keys.duplicates(), keys.tips()]) void client.invalidateQueries({ queryKey })
    },
  })
  if (!doc.duplicates.length) return null
  const may = doc.access.owner && doc.access.canEdit
  return (
    <section aria-label={t('duplicate.title')}>
      <h2 className="mb-1 text-base">{t('duplicate.title')}</h2>
      <ul className="divide-y divide-line">
        {doc.duplicates.map((p) => (
          <li key={p.id} className="flex items-center gap-3">
            <Link to="/documents/$documentId" params={{ documentId: p.id }} className="flex min-h-11 min-w-0 flex-1 items-center gap-1 text-sm hover:underline">
              <span className="min-w-0 flex-1 truncate font-semibold">{p.title}</span>
              <span className="num shrink-0 text-ink-2">{t('stack.pages', { count: p.pageCount })}</span>
            </Link>
            {may && <Button size="sm" aria-label={t('duplicate.separateNamed', { title: p.title })} busy={separate.isPending && separate.variables === p.id} disabled={separate.isPending} onClick={() => separate.mutate(p.id)}>{t('duplicate.separate')}</Button>}
          </li>
        ))}
      </ul>
      {may && <p className="mt-1.5 text-sm text-ink-2">{t('duplicate.separateText')}</p>}
    </section>
  )
}
