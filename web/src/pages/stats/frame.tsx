import type { UseQueryResult } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { Banner, Button, errorText, Skeleton } from '@/ui'
import { Filters, type StatsFilter } from './filters'
import { readPeriod, type Period } from './data'

export type TabProps = { filter: StatsFilter; onFilter: (next: StatsFilter) => void }

/**
 * The filters and what they apply to. `children` are called once all numbers are
 * there. When the filters change, the old numbers stay, paler, until then.
 */
export function Frame<A, B>({ filter, onFilter, owners = true, queries: [a, b], children }: TabProps & {
  /** False where the owner makes no difference. */
  owners?: boolean
  queries: [UseQueryResult<A>, UseQueryResult<B>]
  children: (a: A, b: B, period: Period) => ReactNode
}) {
  const { t } = useTranslation('stats')
  const period = readPeriod(filter)
  const failed = a.error ? a : b.error ? b : null
  const old = a.isPlaceholderData || b.isPlaceholderData
  return (
    <>
      <Filters period={period} own={filter.own ?? false} owners={owners} onChange={onFilter} />
      <div aria-busy={!a.data || !b.data || old} className={cn('mt-8 transition-opacity duration-150', old && 'opacity-60')}>
        {failed ? (
          <Banner tone="danger" action={<Button size="sm" onClick={() => void Promise.all([a.refetch(), b.refetch()])}>{t('retry')}</Button>}>{errorText(failed.error)}</Banner>
        ) : a.data === undefined || b.data === undefined ? (
          <Loading />
        ) : children(a.data, b.data, period)}
      </div>
    </>
  )
}

function Loading() {
  return (
    <div className="flex flex-col gap-12">
      <div className="flex flex-col gap-4"><Skeleton className="h-10 w-48" /><Skeleton className="h-60" /></div>
      <div className="grid gap-12 lg:grid-cols-2"><Skeleton className="h-72" /><Skeleton className="h-72" /></div>
    </div>
  )
}
