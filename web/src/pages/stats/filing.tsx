import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { queries, type FilingStats, type SharedCount, type Stats } from '@/api'
import { useScope } from '@/app/scope'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Fox } from '@/mascot'
import { Button, EmptyState, Section } from '@/ui'
import { Columns, Figure, RankedBars } from './charts'
import { countTicks, readPeriod, sum, toBuckets, waited, type Period } from './data'
import { useDrill, type Drill } from './drill'
import { Frame, type TabProps } from './frame'
import { useBucketNames } from './names'
import { ListButton, Num, Numbers } from './numbers'

export function FilingTab(props: TabProps) {
  const { t } = useTranslation('stats')
  const tenant = useScope()
  const { from, to } = readPeriod(props.filter)
  const own = props.filter.own ?? false
  const query = { from, to, tenant, own: props.filter.own }
  const stats = useQuery(queries.stats(query))
  const filing = useQuery(queries.statsFiling(query))
  return (
    <Frame {...props} queries={[stats, filing]}>
      {(data, f, period) => {
        const any = data.documentsPerMonth.some((m) => m.count) || f.filed + f.inbox + f.sharedByMe + f.sharedWithMe.length + f.storage.length + f.deadlinesMet + f.deadlinesLate + f.deadlinesOpen > 0
        if (!any) {
          return (
            <EmptyState art={<Fox state="read" size={144} />} title={t('filing.empty.title')} action={<Button asChild variant="primary"><Link to="/upload">{t('filing.empty.action')}</Link></Button>}>
              {t('filing.empty.text')}
            </EmptyState>
          )
        }
        return <Content data={data} filing={f} period={period} own={own} tenant={tenant} />
      }}
    </Frame>
  )
}

function Content({ data, filing, period, own, tenant }: { data: Stats; filing: FilingStats; period: Period; own: boolean; tenant: string | undefined }) {
  const drill = useDrill(period, own)
  return (
    <div className="flex flex-col gap-14">
      <InPeriod filing={filing} period={period} tenant={tenant} />
      {data.documentsPerMonth.some((m) => m.count) && (
        <div className="grid gap-x-14 gap-y-14 lg:grid-cols-2">
          <Documents data={data} period={period} drill={drill} />
          <Sources data={data} period={period} drill={drill} />
        </div>
      )}
      <Now filing={filing} own={own} tenant={tenant} />
      <Processing {...data.processing} />
    </div>
  )
}

function InPeriod({ filing: f, period: { from, to }, tenant }: { filing: FilingStats; period: Period; tenant: string | undefined }) {
  const { t, i18n } = useTranslation('stats')
  const { number } = useFormat()
  const deadlines = f.deadlinesMet + f.deadlinesLate + f.deadlinesOpen
  const query = { from, to, tenant }
  if (!f.filed && !deadlines) return <Section title={t('filing.period')} description={t('filing.none')}>{null}</Section>
  return (
    <Section title={t('filing.period')}>
      <Numbers>
        <Num
          label={t('filing.filed.label')}
          value={number(f.filed)}
          action={f.filed > 0 && <ListButton list="filed" title={t('filing.filed.label')} query={query}>{t('openDocuments')}</ListButton>}
        >{t('filing.filed.text')}</Num>
        {f.filed > 0 && <Num label={t('filing.wait.label')} value={waited(f.waitSeconds, i18n.language)}>{t('filing.wait.text', { count: f.filed })}</Num>}
        {f.recognized > 0 && (
          <Num
            label={t('filing.right.label')}
            value={number(f.recognized - f.corrected)}
            unit={t('of', { n: number(f.recognized) })}
            action={f.corrected > 0 && <ListButton list="corrected" title={t('filing.right.listTitle')} query={query}>{t('filing.right.action', { count: f.corrected })}</ListButton>}
          >{t('filing.right.text')}</Num>
        )}
        {deadlines > 0 && (
          <Num
            label={t('filing.deadlines.label')}
            value={number(f.deadlinesMet)}
            unit={t('of', { n: number(deadlines) })}
            action={
              <>
                {f.deadlinesLate > 0 && <ListButton list="late" title={t('filing.deadlines.lateTitle')} query={query}>{t('filing.deadlines.late', { count: f.deadlinesLate })}</ListButton>}
                {f.deadlinesOpen > 0 && <ListButton list="open" title={t('filing.deadlines.openTitle')} query={query}>{t('filing.deadlines.open', { count: f.deadlinesOpen })}</ListButton>}
              </>
            }
          >{t('filing.deadlines.text')}</Num>
        )}
      </Numbers>
    </Section>
  )
}

/** How things are at this moment. The period does not matter here, and the heading says so. */
function Now({ filing: f, own, tenant }: { filing: FilingStats; own: boolean; tenant: string | undefined }) {
  const { t } = useTranslation('stats')
  const fmt = useFormat()
  const { number, list } = fmt
  const { tenants } = useMe()
  const names = (rows: SharedCount[]) => list(rows.map((r) => `${r.name} (${number(r.count)})`))
  const withMe = sum(f.sharedWithMe.map((r) => r.count))
  const stored = f.storage.filter((s) => s.bytes > 0)
  return (
    <Section title={t('filing.now')} description={t('filing.nowText')}>
      <Numbers>
        <Num label={t('filing.inbox.label')} value={number(f.inbox)} action={f.inbox > 0 && <Button asChild variant="quiet" size="sm"><Link to="/inbox">{t('filing.inbox.action')}</Link></Button>}>
          {f.inbox && f.oldestInbox ? t('filing.inbox.text', { count: f.inbox, ago: fmt.ago(f.oldestInbox) }) : t('filing.inbox.none')}
        </Num>
        {stored.length > 0 && (
          <Num label={t('filing.storage.label')} value={fmt.bytes(sum(stored.map((s) => s.bytes)))} action={<ListButton list="largest" title={t('filing.storage.listTitle')} query={{ tenant }}>{t('filing.storage.action')}</ListButton>}>
            {stored.length > 1 && `${list(stored.map((s) => `${tenants.find((x) => x.id === s.tenantId)?.name ?? ''} ${fmt.bytes(s.bytes)}`))}. `}{t('filing.storage.text')}
          </Num>
        )}
        <Num label={t('filing.byMe.label')} value={number(f.sharedByMe)} action={f.sharedByMe > 0 && <Button asChild variant="quiet" size="sm"><Link to="/archive" search={{ shared: 'by_me' }}>{t('openDocuments')}</Link></Button>}>
          {f.sharedTo.length ? t('filing.byMe.text', { names: names(f.sharedTo) }) : t('filing.byMe.none')}
        </Num>
        {/* What others share is not among the own documents, nor among those of a chosen owner. */}
        {!own && !tenant && (
          <Num label={t('filing.withMe.label')} value={number(withMe)} action={withMe > 0 && <Button asChild variant="quiet" size="sm"><Link to="/archive" search={{ shared: 'with_me' }}>{t('openDocuments')}</Link></Button>}>
            {withMe ? t('filing.withMe.text', { names: names(f.sharedWithMe) }) : t('filing.withMe.none')}
          </Num>
        )}
      </Numbers>
    </Section>
  )
}

function Processing({ queued, dead }: Stats['processing']) {
  const { t } = useTranslation('stats')
  return (
    <Section title={t('processing.title')} description={dead ? t('processing.dead', { count: dead }) : queued ? t('processing.queued', { count: queued }) : t('processing.calm')}>
      {dead > 0 && <Button asChild className="self-start"><Link to="/settings/$section" params={{ section: 'jobs' }}>{t('processing.open')}</Link></Button>}
    </Section>
  )
}

function Documents({ data, period, drill }: { data: Stats; period: Period; drill: Drill }) {
  const { t } = useTranslation('stats')
  const { number } = useFormat()
  const names = useBucketNames()
  const buckets = toBuckets(data.documentsPerMonth.map((r) => ({ month: r.month, value: r.count })), period)
  const total = sum(buckets.map((b) => b.value))
  return (
    <Figure
      title={t('documentsPerMonth.title')}
      description={t('documentsPerMonth.text', { count: total })}
      table={{ rows: buckets, rowKey: (b) => b.key, columns: [{ key: 'm', header: t(`column.${buckets[0]?.unit ?? 'month'}`), cell: names.long }, { key: 'v', header: t('column.documents'), align: 'end', cell: (b) => number(b.value) }] }}
    >
      <Columns
          key={`${period.from}${period.to}`}
        tone="count"
        height={220}
        label={t('documentsPerMonth.title')}
        items={names.items(buckets)}
        ticks={countTicks(Math.max(...buckets.map((b) => b.value)))}
        format={(v) => t('documents', { count: v })}
        formatTick={number}
        onOpen={(key) => {
          const b = buckets.find((x) => x.key === key)
          if (b) drill.openRange({ from: b.from, to: b.to })
        }}
      />
    </Figure>
  )
}

function Sources({ data, period, drill }: { data: Stats; period: Period; drill: Drill }) {
  const { t } = useTranslation('stats')
  const { number } = useFormat()
  const items = [...data.bySource].sort((a, b) => b.count - a.count).map((s) => ({ key: s.kind, name: t(`domain:source.${s.kind}`), value: s.count }))
  return (
    <Figure
      title={t('sources.title')}
      description={t('sources.text')}
      table={{ rows: items, rowKey: (r) => r.key, columns: [{ key: 'n', header: t('column.source'), cell: (r) => r.name }, { key: 'v', header: t('column.documents'), align: 'end', cell: (r) => number(r.value) }] }}
    >
      <RankedBars tone="count" label={t('sources.title')} items={items} format={number} onOpen={(i) => drill.openRange(period, { source: i.key as Stats['bySource'][number]['kind'] })} />
    </Figure>
  )
}
