import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { RecurringCost } from '@/api'
import { useCategoryName } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Button, Section } from '@/ui'
import { sum } from './data'
import type { Drill } from './drill'

const SHOWN = 8

/** Contracts and the like, found in the bills of the last two years. */
export function Recurring({ items, drill }: { items: RecurringCost[]; drill: Drill }) {
  const { t } = useTranslation('stats')
  const { money, date, list } = useFormat()
  const categoryName = useCategoryName()
  const [all, setAll] = useState(false)
  if (!items.length) return <Section title={t('recurring.title')} description={t('recurring.none')}>{null}</Section>
  const totals = [...new Set(items.map((i) => i.currency))].map((c) => money(sum(items.filter((i) => i.currency === c).map((i) => Number(i.perYear))), c))
  const cut = !all && items.length > SHOWN + 1
  return (
    <Section title={t('recurring.title')} description={t('recurring.text')}>
      <p>
        <span className="block text-2xl font-bold">{t('recurring.total', { amount: list(totals) })}</span>
        <span className="text-sm text-ink-2">{t('recurring.estimate')}</span>
      </p>
      <ul aria-label={t('recurring.title')} className="-mx-2 grid gap-x-14 lg:grid-cols-2">
        {(cut ? items.slice(0, SHOWN) : items).map((r) => {
          const category = r.categoryName ? categoryName({ key: r.categoryKey, name: r.categoryName }) : undefined
          return (
            <li key={`${r.name}${r.categoryName}${r.currency}${r.every}`} className="border-b border-line">
              <button
                type="button"
                onClick={() => drill.openRow({ kind: 'correspondent', id: r.correspondentId, name: r.name }, { from: r.first, to: r.last })}
                className="flex w-full items-start gap-4 rounded-sm px-2 py-3 text-left transition-colors duration-150 hover:bg-hover active:bg-press"
              >
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">{r.name}</span>
                  <span className="block text-sm text-ink-2">{[category, t('recurring.last', { date: date(r.last) })].filter(Boolean).join(' · ')}</span>
                  {r.before && r.since && (
                    <span className="mt-0.5 block text-sm">{t(Number(r.amount) > Number(r.before) ? 'recurring.up' : 'recurring.down', { date: date(r.since), before: money(r.before, r.currency) })}</span>
                  )}
                </span>
                <span className="shrink-0 text-right">
                  <span className="num block font-semibold">{money(r.amount, r.currency)}</span>
                  <span className="block text-sm text-ink-2">{t(`recurring.every.${r.every}`)}{r.varies && <span className="block">{t('recurring.varies')}</span>}</span>
                </span>
              </button>
            </li>
          )
        })}
      </ul>
      {cut && <Button variant="quiet" size="sm" className="-ml-3 self-start" onClick={() => setAll(true)}>{t('showAll', { count: items.length })}</Button>}
    </Section>
  )
}
