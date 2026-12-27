import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowRightLeftIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Handover } from '@/api'
import { flashFox } from '@/app/fox'
import { useMe, useWritableTenants } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Button, Card, toast, toastError } from '@/ui'

type Action = 'accept' | 'decline' | 'withdraw'

/** Documents other people want to give away, and those the user has offered. */
export function useHandovers() {
  const mine = useWritableTenants()
  const { data } = useQuery(queries.handovers())
  const items = data?.items ?? []
  const incoming = items.filter((h) => mine.some((x) => x.id === h.toTenantId))
  return { incoming, outgoing: items.filter((h) => !incoming.includes(h)) }
}

function useAnswer() {
  const { t } = useTranslation('inbox')
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ h, action }: { h: Handover; action: Action }) => api.handovers[action](h.id),
    onSuccess: (_, { h, action }) => {
      if (action === 'accept') flashFox('catch')
      toast({ title: t(`handover.done.${action}`, { title: h.title }), tone: 'success' })
    },
    onError: toastError,
    onSettled: () => {
      for (const queryKey of [keys.handovers(), keys.documents(), keys.tips(), keys.me()]) void client.invalidateQueries({ queryKey })
    },
  })
}

/** Needs an answer, so it stands above the documents. */
export function IncomingHandovers({ items }: { items: Handover[] }) {
  const { t } = useTranslation('inbox')
  const format = useFormat()
  const { user } = useMe()
  const answer = useAnswer()
  if (!items.length) return null
  return (
    <ul className="mb-4 flex flex-col gap-3" aria-label={t('handover.incoming')}>
      {items.map((h) => (
        <li key={h.id}>
          <Card className="flex flex-wrap items-center gap-x-4 gap-y-3 p-4">
            <ArrowRightLeftIcon aria-hidden className="size-5 shrink-0 text-spruce" />
            <div className="min-w-48 flex-1">
              <p className="font-semibold">{h.title}</p>
              <p className="text-sm text-ink-2">{t(h.toTenantId === user.personalTenantId ? 'handover.from' : 'handover.fromFor', { name: h.fromName, to: h.toName })} · {format.ago(h.createdAt)}</p>
            </div>
            <div className="flex gap-2 max-sm:w-full max-sm:*:flex-1">
              <Button variant="quiet" disabled={answer.isPending} onClick={() => answer.mutate({ h, action: 'decline' })}>{t('handover.decline')}</Button>
              <Button disabled={answer.isPending} onClick={() => answer.mutate({ h, action: 'accept' })}>{t('handover.accept')}</Button>
            </div>
          </Card>
        </li>
      ))}
    </ul>
  )
}

export function OutgoingHandovers({ items }: { items: Handover[] }) {
  const { t } = useTranslation('inbox')
  const answer = useAnswer()
  if (!items.length) return null
  return (
    <section className="mt-10">
      <h2 className="text-base">{t('handover.outgoing')}</h2>
      <ul className="mt-1 divide-y divide-line">
        {items.map((h) => (
          <li key={h.id} className="flex items-center gap-3 py-2.5">
            <div className="min-w-0 flex-1 text-sm">
              <p className="font-semibold">{h.title}</p>
              <p className="text-ink-2">{t('handover.to', { name: h.toName })}</p>
            </div>
            <Button size="sm" variant="quiet" disabled={answer.isPending} onClick={() => answer.mutate({ h, action: 'withdraw' })}>{t('handover.withdraw')}</Button>
          </li>
        ))}
      </ul>
    </section>
  )
}
