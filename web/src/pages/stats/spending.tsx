import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type SpendingStats, type Stats } from '@/api'
import { useScope } from '@/app/scope'
import { useCategoryName } from '@/components/document'
import { localDay, useFormat } from '@/lib/format'
import { Fox } from '@/mascot'
import { EmptyState, Section, Segmented, type Column } from '@/ui'
import { BeforeKey, Columns, Figure, RankedBars, ReferenceKey, type RankItem } from './charts'
import { average, currenciesOf, isUnassigned, niceTicks, readPeriod, sum, toBuckets, withBefore, type Period } from './data'
import { useDrill, type Drill } from './drill'
import { Frame, type TabProps } from './frame'
import { useBucketNames } from './names'
import { Recurring } from './recurring'

export function SpendingTab(props: TabProps) {
  const { t } = useTranslation('stats')
  const tenant = useScope()
  const { from, to } = readPeriod(props.filter)
  const query = { from, to, tenant, own: props.filter.own }
  const stats = useQuery(queries.stats(query))
  const more = useQuery(queries.statsSpending(query))
  return (
    <Frame {...props} queries={[stats, more]}>
      {(data, more, period) => data.documentsPerMonth.every((m) => !m.count) && !more.recurring.length
        ? <EmptyState art={<Fox state="read" size={144} />} title={t('empty.title')}>{t('empty.text')}</EmptyState>
        : <Charts data={data} more={more} period={period} own={props.filter.own ?? false} />}
    </Frame>
  )
}

function Charts({ data, more, period, own }: { data: Stats; more: SpendingStats; period: Period; own: boolean }) {
  const drill = useDrill(period, own)
  return (
    <div className="flex flex-col gap-14">
      <Spending data={data} more={more} period={period} drill={drill} />
      <Recurring items={more.recurring} drill={drill} />
    </div>
  )
}

/** `id` is null when the bar stands for several entries of the same name, or for none. */
type Row = RankItem & { id: string | null; rawKey?: string | null }
const idOf = (rows: Row[], item: RankItem) => rows.find((r) => r.key === item.key)?.id ?? null

function Spending({ data, more, period, drill }: { data: Stats; more: SpendingStats; period: Period; drill: Drill }) {
  const { t } = useTranslation('stats')
  const { money, moneyRound, date } = useFormat()
  const names = useBucketNames()
  const categoryName = useCategoryName()
  const currencies = currenciesOf(data)
  const [picked, setPicked] = useState<string | null>(null)
  const currency = currencies.includes(picked ?? '') ? (picked ?? '') : (currencies[0] ?? 'EUR')
  const format = (v: number) => money(v, currency)
  if (!currencies.length) return <Section title={t('spending.title')} description={t('spending.none')}>{null}</Section>

  const buckets = toBuckets(data.spendPerMonth.filter((r) => r.currency === currency).map((r) => ({ month: r.month, value: Number(r.total) })), period, 100)
  const total = sum(buckets.map((b) => b.value))
  const mean = average(buckets, localDay())
  const reference = buckets.length > 2 && mean > 0 ? mean : undefined
  const unit = buckets[0]?.unit ?? 'month'
  const share = (v: number, all: number) => (all > 0 ? v / all : 0)
  const categoryKey = (r: { key?: string | null; name: string }) => r.key ?? `name:${r.name}`
  const inCurrency = <T extends { currency: string }>(rows: readonly T[]) => rows.filter((r) => r.currency === currency)
  const compared = inCurrency(more.totals)[0]
  // Without a bill from back then there is nothing to compare with.
  const comparable = more.compared !== null && compared !== undefined && compared.beforeCount > 0
  const change = (now: number, before: number) => {
    const by = Math.round((now - before) * 100) / 100
    return by ? t(by > 0 ? 'before.more' : 'before.less', { amount: format(Math.abs(by)) }) : t('before.same')
  }
  const note = (now: number, before: number) => (before > 0 ? change(now, before) : t('before.new'))
  const categories: Row[] = withBefore(
    inCurrency(data.spendByCategory).map((r) => ({ key: categoryKey({ key: r.key, name: r.categoryName }), id: r.id, rawKey: r.key, name: r.categoryName, value: Number(r.total) })),
    comparable ? inCurrency(more.categories).map((r) => ({ ...r, rawKey: r.key ?? null, key: categoryKey(r) })) : [], note,
  ).map((r) => ({ ...r, ...(isUnassigned({ id: r.id, key: r.rawKey, name: r.name }) ? { name: t('categories.nothing'), fixed: true } : { name: categoryName({ key: r.rawKey ?? null, name: r.name }) }) }))
  const senders: Row[] = withBefore(
    inCurrency(data.spendByCorrespondent).map((r) => ({ key: r.name.toLowerCase(), id: r.id, name: r.name, value: Number(r.total) })),
    comparable ? inCurrency(more.correspondents).map((r) => ({ ...r, key: r.name.toLowerCase() })) : [], note,
  ).map((r) => ({ ...r, ...(isUnassigned({ id: r.id, name: r.name }) ? { name: t('senders.nothing'), fixed: true } : {}) }))
  const months = new Map(comparable ? inCurrency(more.months).map((r) => [r.name, Number(r.before)]) : [])
  const monthNote = (key: string) => (comparable && unit === 'month' && key <= more.compared!.to.slice(0, 7) ? t('before.month', { amount: format(months.get(key) ?? 0) }) : undefined)
  const beforeColumn = <R,>(cell: (r: R) => number | undefined): Column<R>[] =>
    comparable ? [{ key: 'before', header: t('column.before'), align: 'end', cell: (r) => { const v = cell(r); return v === undefined ? '–' : format(v) } }] : []
  const rankColumns = (header: string): Column<RankItem>[] => [
    { key: 'name', header, cell: (r) => r.name },
    { key: 'value', header: t('column.amount'), align: 'end', cell: (r) => format(r.value) },
    ...beforeColumn<RankItem>((r) => r.before ?? 0),
    { key: 'share', header: t('column.share'), align: 'end', wideOnly: true, cell: (r) => <Percent value={share(r.value, total)} /> },
  ]
  return (
    <>
      <Figure
        title={t('spending.title')}
        description={t('spending.text')}
        table={{ rows: buckets, rowKey: (b) => b.key, columns: [{ key: 'm', header: t(`column.${unit}`), cell: names.long }, { key: 'v', header: t('column.amount'), align: 'end', cell: (b) => format(b.value) }, ...(unit === 'month' ? beforeColumn<(typeof buckets)[number]>((b) => (monthNote(b.key) ? (months.get(b.key) ?? 0) : undefined)) : [])] }}
      >
        <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-3">
          <p>
            <span className="block text-3xl font-bold tracking-[-0.02em]">{format(total)}</span>
            {reference !== undefined && <ReferenceKey>{t('spending.mean', { amount: format(mean), context: unit })}</ReferenceKey>}
            {comparable && more.compared && (
              <span className="mt-1 block text-sm text-ink-2">
                <strong className="font-semibold text-ink">{change(Number(compared.total), Number(compared.before))}</strong>{' '}
                {t('before.text', { from: date(more.compared.from), to: date(more.compared.to), now: format(Number(compared.total)), before: format(Number(compared.before)), bills: t('before.bills', { count: compared.count }), beforeBills: t('before.bills', { count: compared.beforeCount }) })}
              </span>
            )}
          </p>
          {currencies.length > 1 && <Segmented label={t('currency')} value={currency} onChange={setPicked} options={currencies.map((c) => ({ value: c, label: c }))} />}
        </div>
        <Columns
          key={`${period.from}${period.to}`}
          tone="money"
          label={t('spending.title')}
          items={names.items(buckets).map((i) => ({ ...i, note: monthNote(i.key) }))}
          ticks={niceTicks(Math.min(...buckets.map((b) => b.value)), Math.max(...buckets.map((b) => b.value)))}
          format={format}
          formatTick={(v) => moneyRound(v, currency)}
          reference={reference}
          onOpen={(key) => {
            const b = buckets.find((x) => x.key === key)
            if (b) drill.openRange({ from: b.from, to: b.to }, { amountMin: '0.01' })
          }}
        />
      </Figure>
      {comparable && <p className="-mb-8"><BeforeKey>{t('before.key')}</BeforeKey></p>}
      <div className="grid gap-x-14 gap-y-14 lg:grid-cols-2">
        <Figure title={t('categories.title')} table={{ rows: categories, rowKey: (r) => r.key, columns: rankColumns(t('column.category')) }}>
          <RankedBars tone="money" label={t('categories.title')} items={categories} format={format} onOpen={(i) => drill.openRow({ kind: 'category', id: idOf(categories, i), key: i.key.startsWith('name:') ? null : i.key, name: i.name })} />
        </Figure>
        <Figure title={t('senders.title')} table={{ rows: senders, rowKey: (r) => r.key, columns: rankColumns(t('column.sender')) }}>
          <RankedBars tone="money" label={t('senders.title')} items={senders} format={format} onOpen={(i) => drill.openRow({ kind: 'correspondent', id: idOf(senders, i), name: i.name })} />
        </Figure>
      </div>
    </>
  )
}

function Percent({ value }: { value: number }) {
  const { percent } = useFormat()
  return <>{percent(value)}</>
}

