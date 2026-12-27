import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type StatsList, type StatsQuery } from '@/api'
import { useMe } from '@/app/session'
import { TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Banner, Button, errorText, Sheet, Skeleton } from '@/ui'

/** Single numbers with a word about each, for what needs no chart. */
export function Numbers({ children }: { children: ReactNode }) {
  return <dl className="grid gap-x-14 border-b border-line sm:grid-cols-2">{children}</dl>
}

/** `action` leads to what was counted. */
export function Num({ label, value, unit, children, action }: { label: string; value: ReactNode; /** Smaller, after the value. */ unit?: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col border-t border-line py-4">
      <dt className="text-sm font-medium text-ink-2">{label}</dt>
      <dd className="flex min-w-0 flex-1 flex-col items-start">
        <span className="mt-0.5 text-2xl font-bold">{value}{unit && <span className="ml-1.5 text-base font-medium text-ink-2">{unit}</span>}</span>
        {children && <span className="mt-1 max-w-[46ch] text-sm text-ink-2">{children}</span>}
        {action && <span className="-ml-3 flex flex-wrap pt-1.5">{action}</span>}
      </dd>
    </div>
  )
}

export function ListButton({ list, title, query, children }: { list: StatsList; title: string; query: StatsQuery; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="quiet" size="sm" className="touch" onClick={() => setOpen(true)}>{children}</Button>
      <Sheet open={open} onOpenChange={setOpen} title={title}>{open && <Documents list={list} query={query} />}</Sheet>
    </>
  )
}

function Documents({ list, query }: { list: StatsList; query: StatsQuery }) {
  const { t } = useTranslation('stats')
  const fmt = useFormat()
  const { user, tenants } = useMe()
  const { data, error, refetch } = useQuery(queries.statsDocuments(list, query))
  if (error) return <Banner tone="danger" action={<Button size="sm" onClick={() => void refetch()}>{t('retry')}</Button>}>{errorText(error)}</Banner>
  if (!data) return <div className="flex flex-col gap-3">{[1, 2, 3].map((n) => <Skeleton key={n} className="h-12" />)}</div>
  return (
    <>
      <ul className="-mx-2 divide-y divide-line">
        {data.items.map((d, i) => {
          const owner = d.tenantId === user.personalTenantId ? undefined : tenants.find((x) => x.id === d.tenantId)
          return (
            // A document can be in the list twice, with two deadlines.
            <li key={`${d.id}${i}`}>
              <Link to="/documents/$documentId" params={{ documentId: d.id }} className="flex min-h-14 items-center gap-4 rounded-sm px-2 py-2.5 transition-colors duration-150 hover:bg-hover active:bg-press">
                <span className="min-w-0 flex-1">
                  <span className="line-clamp-2 text-sm font-medium">{d.title}</span>
                  {owner && <span className="mt-0.5 block text-xs text-ink-2"><TenantLabel tenant={owner} /></span>}
                </span>
                <span className="num shrink-0 text-sm text-ink-2">{list === 'largest' ? fmt.bytes(d.size) : fmt.date(d.date)}</span>
              </Link>
            </li>
          )
        })}
      </ul>
      {data.total > data.items.length && <p className="pt-4 text-sm text-ink-2">{t('list.more', { count: data.items.length, all: fmt.number(data.total) })}</p>}
    </>
  )
}
