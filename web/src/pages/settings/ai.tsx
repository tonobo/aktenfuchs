import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { HourglassIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type AiSpent, type MyAi } from '@/api'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Banner, Button, Progress } from '@/ui'
import { OwnAiSettings, OwnUse } from './own-ai'
import { Area, Loaded } from './parts'

/** Amounts of a few cents: what costs something never looks like nothing. */
export function useCost() {
  const { t } = useTranslation('settings')
  const { money } = useFormat()
  return (eur: number) => (eur > 0 && eur < 0.01 ? t('aiUse.less', { amount: money(0.01) }) : money(eur))
}

export function AiArea() {
  const { t } = useTranslation('settings')
  const mine = useQuery(queries.ai())
  return (
    <Area title={t('area.ai.title')} description={t('area.ai.text')}>
      <Loaded query={mine}>
        {(ai) => (
          <div className="flex flex-col gap-10">
            {ai.own ? <OwnUse ai={ai} own={ai.own} /> : ai.enabled ? <Mine ai={ai} /> : <Banner title={t('aiUse.off')}>{t('aiUse.offText')}</Banner>}
            <OwnAiSettings ai={ai} />
          </div>
        )}
      </Loaded>
    </Area>
  )
}

function Mine({ ai }: { ai: MyAi }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { user } = useMe()
  const values = { date: fmt.date(ai.resumes), names: ai.admins.length ? fmt.list(ai.admins) : t('aiUse.somebody') }
  return (
    <div className="flex flex-col gap-6">
      {ai.refusal && (
        <Banner
          icon={<HourglassIcon aria-hidden />}
          title={t(`aiUse.${ai.refusal}.title`)}
          action={user.isAdmin && <Button size="sm" asChild><Link to="/settings/$section" params={{ section: 'admin' }}>{t('aiUse.toAdmin')}</Link></Button>}
        >
          {t(`aiUse.${ai.refusal}.${user.isAdmin ? 'admin' : 'text'}`, values)}{ai.waiting > 0 && ` ${t('aiUse.waiting', { count: ai.waiting })}`}
        </Banner>
      )}
      <Meter label={t('aiUse.month', { month: fmt.month(ai.month) })} spent={ai.spent.total} cap={ai.cap} />
      <Parts spent={ai.spent} />
      <div className="flex max-w-[62ch] flex-col gap-2 text-sm text-ink-2">
        {ai.paysFor.length > 0 && <p>{t('aiUse.paysFor', { names: fmt.list(ai.paysFor) })}</p>}
        <Estimate rate={ai.eurPerUsd} guess={!ai.priced} />
      </div>
    </div>
  )
}

/** One amount, large, and how much of the limit it is. */
export function Meter({ label, spent, cap }: { label: ReactNode; spent: number; cap: number | null }) {
  const { t } = useTranslation('settings')
  const { money } = useFormat()
  const cost = useCost()
  const share = cap === null ? null : cap === 0 ? 100 : Math.min(100, (spent / cap) * 100)
  return (
    <div>
      <p className="text-sm text-ink-2">{label}</p>
      <p className="num mt-0.5 flex flex-wrap items-baseline gap-x-2">
        <span className="text-2xl font-semibold">{cost(spent)}</span>
        <span className="text-ink-2">{cap === null ? t('aiUse.noCap') : t('aiUse.of', { cap: money(cap) })}</span>
        {cap !== null && spent < cap && <span className="ml-auto text-sm text-ink-2">{t('aiUse.left', { amount: cost(cap - spent) })}</span>}
      </p>
      {share !== null && <Progress className="mt-3" value={share} label={t('aiUse.bar', { percent: Math.floor(share) })} />}
    </div>
  )
}

export function Parts({ spent }: { spent: AiSpent }) {
  const { t } = useTranslation('settings')
  const cost = useCost()
  return (
    <dl className="divide-y divide-line border-y border-line text-sm">
      {(['chat', 'documents', 'search'] as const).map((k) => (
        <div key={k} className="flex items-baseline justify-between gap-6 py-3">
          <dt className="font-medium text-ink-2">{t(`aiUse.${k}`)}</dt>
          <dd className="num">{cost(spent[k])}</dd>
        </div>
      ))}
    </dl>
  )
}

/** These are never bills. */
export function Estimate({ rate, guess }: { rate: number | null; guess?: boolean }) {
  const { t } = useTranslation('settings')
  const { money } = useFormat()
  return <p>{t('aiUse.estimate')}{rate !== null && ` ${t('aiUse.rate', { rate: money(rate) })}`}{guess && ` ${t('aiUse.guess')}`}</p>
}
