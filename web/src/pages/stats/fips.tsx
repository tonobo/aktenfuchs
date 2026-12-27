import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { queries, type FipsStats, type Stats } from '@/api'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Button, Section, Table, type Column } from '@/ui'
import { Columns, Figure } from './charts'
import { niceTicks, readPeriod, toBuckets, usageByModel, type ModelUsage, type Period } from './data'
import { Frame, type TabProps } from './frame'
import { useBucketNames } from './names'
import { ListButton, Num, Numbers } from './numbers'

/** The own questions, which nobody else sees, and what the AI has cost. Both are about all owners together. */
export function FipsTab(props: TabProps) {
  const { from, to } = readPeriod(props.filter)
  const fips = useQuery(queries.statsFips({ from, to }))
  const stats = useQuery(queries.stats({ from, to }))
  return (
    <Frame {...props} owners={false} queries={[fips, stats]}>
      {(fips, data, period) => (
        <div className="flex flex-col gap-14">
          <Questions fips={fips} period={period} />
          <Services data={data} period={period} />
        </div>
      )}
    </Frame>
  )
}

function Questions({ fips: f, period: { from, to } }: { fips: FipsStats; period: Period }) {
  const { t } = useTranslation('stats')
  const { number, money } = useFormat()
  const { features } = useMe()
  const cost = Number(f.cost)
  const ask = features.ai && <Button asChild className="self-start"><Link to="/chat">{t('fips.ask')}</Link></Button>
  if (!f.questions && !cost) return <Section title={t('fips.title')} description={t(features.ai ? 'fips.none' : 'fips.off')}>{ask}</Section>
  return (
    <Section title={t('fips.title')} description={t('fips.text')}>
      <Numbers>
        <Num label={t('fips.questions.label')} value={number(f.questions)} action={f.questions > 0 && <Button asChild variant="quiet" size="sm"><Link to="/chat">{t('fips.questions.action')}</Link></Button>}>
          {t('fips.questions.text', { count: f.chats })}
        </Num>
        {f.documents > 0 && (
          <Num label={t('fips.documents.label')} value={number(f.documents)} action={<ListButton list="read" title={t('fips.documents.label')} query={{ from, to }}>{t('openDocuments')}</ListButton>}>
            {t('fips.documents.text')}
          </Num>
        )}
        <Num label={t('fips.cost.label')} value={cost > 0 && cost < 0.01 ? t('fips.cost.less', { amount: money(0.01) }) : t('about', { amount: money(cost) })}>{t('fips.cost.text')}</Num>
      </Numbers>
    </Section>
  )
}

/** What the AI services cost, for those who manage documents. */
function Services({ data, period }: { data: Stats; period: Period }) {
  const { t } = useTranslation('stats')
  const { money, moneyRound, number } = useFormat()
  const names = useBucketNames()
  const models = usageByModel(data.ai)
  const cost = models.reduce((n, m) => n + m.cost, 0)
  const columns: Column<ModelUsage>[] = [
    {
      key: 'model',
      header: t('column.model'),
      cell: (m) => (
        <>
          <span className="block font-medium">{m.model.split('/').at(-1)}</span>
          <span className="block text-xs text-ink-2">{t(`provider.${m.provider}`, { defaultValue: m.provider })}<span className="md:hidden">{` · ${amount(m)}`}</span></span>
        </>
      ),
    },
    { key: 'amount', header: t('column.usage'), align: 'end', wideOnly: true, cell: (m) => amount(m) },
    { key: 'cost', header: t('column.cost'), align: 'end', cell: (m) => money(m.cost) },
  ]
  const amount = (m: ModelUsage) => (m.pages ? t('ai.pages', { count: m.pages, n: number(m.pages) }) : t('ai.tokens', { n: number(m.tokens) }))
  const buckets = toBuckets(data.ai.map((r) => ({ month: r.month, value: Number(r.cost) })), period, 100)
  const max = Math.max(...buckets.map((b) => b.value))
  return (
    <>
      <div className="grid gap-x-14 gap-y-14 lg:grid-cols-2">
        {models.length === 0 ? <Section title={t('ai.title')} description={t('ai.none')}>{null}</Section> : (
          <>
            <Figure
              title={t('ai.title')}
              description={t('ai.text', { amount: money(cost) })}
              table={{ rows: buckets, rowKey: (b) => b.key, columns: [{ key: 'm', header: t(`column.${buckets[0]?.unit ?? 'month'}`), cell: names.long }, { key: 'v', header: t('column.cost'), align: 'end', cell: (b) => money(b.value) }] }}
            >
              <Columns key={`${period.from}${period.to}`} tone="money" height={200} label={t('ai.title')} items={names.items(buckets)} ticks={niceTicks(0, max)} format={(v) => money(v)} formatTick={(v) => (max < 10 ? money(v) : moneyRound(v))} />
            </Figure>
            <Section title={t('ai.models')} description={t('ai.modelsText')}>
              <Table caption={t('ai.models')} columns={columns} rows={models} rowKey={(m) => `${m.provider}/${m.model}`} />
            </Section>
          </>
        )}
      </div>
    </>
  )
}
