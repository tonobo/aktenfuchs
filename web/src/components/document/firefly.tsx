import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LandmarkIcon, XIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type FireflySuggestion, type List } from '@/api'
import { useFormat } from '@/lib/format'
import { Button, IconButton, toast, toastError } from '@/ui'
import { Row } from './notices'
import { safeUrl } from './values'

const DECIDE = ['decideTransaction']

/** Links a document with a suggested transaction, or drops the suggestion. Both show at once. */
export function useTransactions() {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const decide = useMutation({
    mutationKey: DECIDE,
    mutationFn: ({ s, take }: { s: FireflySuggestion; take: boolean }) => (take ? api.firefly.accept(s.id) : api.firefly.dismiss(s.id)),
    onMutate: async ({ s, take }) => {
      await client.cancelQueries({ queryKey: keys.fireflySuggestions() })
      const before = client.getQueriesData({ queryKey: keys.fireflySuggestions() })
      client.setQueriesData<List<FireflySuggestion>>({ queryKey: keys.fireflySuggestions() }, (old) => {
        if (!old) return old
        // One transaction is enough, so the others for this document are gone as well.
        const items = old.items.filter((x) => (take ? x.documentId !== s.documentId : x.id !== s.id))
        return { ...old, items, total: items.length }
      })
      return before
    },
    onSuccess: (_, { take }) => toast({ title: t(take ? 'booking.linked' : 'booking.gone'), tone: 'success' }),
    onError: (err, _vars, before) => {
      before?.forEach(([key, data]) => client.setQueryData(key, data))
      toastError(err)
    },
    onSettled: (_data, _err, { s }) => {
      // While another decision is on its way, a reload would bring its suggestion back.
      if (client.isMutating({ mutationKey: DECIDE }) === 1) void client.invalidateQueries({ queryKey: keys.fireflySuggestions() })
      void client.invalidateQueries({ queryKey: keys.document(s.documentId) })
    },
  })
  return { accept: (s: FireflySuggestion) => decide.mutate({ s, take: true }), dismiss: (s: FireflySuggestion) => decide.mutate({ s, take: false }) }
}

/** What one needs to recognise a transaction, and the way to look at it. */
export function TransactionFacts({ suggestion: s }: { suggestion: FireflySuggestion }) {
  const { t } = useTranslation('document')
  const format = useFormat()
  const href = safeUrl(s.url)
  return (
    <>
      <span className="block">{[s.title, s.counterparty].filter(Boolean).join(' · ')}</span>
      <span className="block"><span className="num font-semibold text-ink">{format.money(Number(s.amount), s.currency)}</span>{' · '}{format.date(s.date)}</span>
      {href && <a href={href} target="_blank" rel="noreferrer noopener" className="touch relative inline-block underline underline-offset-2 hover:text-ink">{t('booking.see')}</a>}
    </>
  )
}

/** Transactions that may have paid this document. Without them, or if they cannot be loaded, nothing is shown. */
export function TransactionRows({ documentId }: { documentId: string }) {
  const { t } = useTranslation('document')
  const { data } = useQuery(queries.fireflySuggestions({ document: documentId }))
  const { accept, dismiss } = useTransactions()
  if (!data?.items.length) return null
  return (
    <ul className="flex flex-col gap-2">
      {data.items.map((s) => (
        <Row
          key={s.id}
          icon={<LandmarkIcon aria-hidden />}
          text={t('booking.may')}
          note={<TransactionFacts suggestion={s} />}
          action={
            <span className="flex shrink-0 items-center gap-1">
              <Button size="sm" onClick={() => accept(s)}>{t('booking.link')}</Button>
              <IconButton size="sm" label={t('booking.no', { title: s.title })} onClick={() => dismiss(s)}><XIcon /></IconButton>
            </span>
          }
        />
      ))}
    </ul>
  )
}
