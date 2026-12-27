import { useQuery } from '@tanstack/react-query'
import { DownloadIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Export } from '@/api'
import { exportVolumeUrl } from '@/api/client'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Badge, Button, Field, Section, Select, Spinner, Switch } from '@/ui'
import { Area, canManage, Choices, Loaded, Nothing, OwnerSelect, Row, Rows, useAct } from './parts'

/** Usable bytes per disc, a little below the size printed on it. */
const DISCS = { cd: 700_000_000, dvd: 4_700_000_000, bd: 25_000_000_000 } as const
type Disc = keyof typeof DISCS
/** A phone can unpack the smallest. The largest fits on every USB stick. */
const PARTS = { phone: 500_000_000, medium: 2_000_000_000, stick: 4_000_000_000, any: undefined } as const
type Part = keyof typeof PARTS

export function ExportArea() {
  const { t } = useTranslation('settings')
  const { tenants, user } = useMe()
  const owners = tenants.filter((x) => x.kind !== 'virtual' && canManage(x))
  const [tenantId, setTenantId] = useState(user.personalTenantId)
  const [format, setFormat] = useState<Export['format']>('zip')
  const [disc, setDisc] = useState<Disc>('dvd')
  const [part, setPart] = useState<Part>('phone')
  const [byYear, setByYear] = useState(false)
  const split = { zip: { volumeSize: PARTS[part], byYear }, tar: {}, iso: { volumeSize: DISCS[disc] } }[format]
  const exports = useQuery({
    ...queries.exports(),
    // The server reports finished jobs by itself; this only covers a lost connection.
    refetchInterval: (q) => (q.state.data?.items.some((x) => x.state === 'queued' || x.state === 'running') ? 10_000 : false),
  })
  const start = useAct(() => api.exports.create({ tenantId, format, ...split }), { refresh: [keys.exports()], done: t('export.started') })
  return (
    <Area title={t('area.export.title')} description={t('area.export.text')}>
      <div className="flex max-w-lg flex-col gap-6">
        <OwnerSelect label={t('export.owner')} tenants={owners} value={tenantId} onChange={setTenantId} />
        <Choices label={t('export.format')} value={format} onChange={setFormat} options={(['zip', 'iso', 'tar'] as const).map((value) => ({ value, title: t(`export.${value}`), hint: t(`export.${value}Hint`) }))} />
        {format === 'zip' && (
          <>
            <Field label={t('export.part')} hint={t('export.partHint')}>
              <Select value={part} onChange={(e) => setPart(e.target.value as Part)} className="max-w-60">{(Object.keys(PARTS) as Part[]).map((p) => <option key={p} value={p}>{t(`export.parts.${p}`)}</option>)}</Select>
            </Field>
            <Switch checked={byYear} onCheckedChange={setByYear} label={t('export.byYear')} hint={t('export.byYearHint')} />
          </>
        )}
        {format === 'iso' && (
          <Field label={t('export.disc')} hint={t('export.discHint')}>
            <Select value={disc} onChange={(e) => setDisc(e.target.value as Disc)} className="max-w-60">{(Object.keys(DISCS) as Disc[]).map((d) => <option key={d} value={d}>{t(`export.${d}`)}</option>)}</Select>
          </Field>
        )}
        <Button variant="primary" busy={start.isPending} className="self-start" onClick={() => start.mutate()}>{t('export.start')}</Button>
        <p className="text-sm text-ink-2">{t('export.scope')}</p>
      </div>
      <Section title={t('export.list')}>
        <Loaded query={exports}>{({ items }) => (items.length ? <Rows>{items.map((x) => <ExportRow key={x.id} item={x} />)}</Rows> : <Nothing>{t('export.none')}</Nothing>)}</Loaded>
      </Section>
    </Area>
  )
}

function ExportRow({ item }: { item: Export }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { tenants } = useMe()
  const busy = item.state === 'queued' || item.state === 'running'
  return (
    <Row
      title={tenants.find((x) => x.id === item.tenantId)?.name ?? ''}
      sub={
        <>
          <span className="block">{`${t(`export.${item.format}Short`)} · ${fmt.dateTime(item.createdAt)}`}</span>
          {item.state === 'failed' && <span className="block text-danger">{t('export.failed')}</span>}
          {item.state === 'done' && (
            <span className="mt-2 flex flex-wrap gap-2">
              {item.volumes.map((v) => (
                <Button key={v.n} asChild size="sm">
                  <a href={exportVolumeUrl(item.id, v.n)} download={v.filename}><DownloadIcon aria-hidden />{t(v.fromYear ? 'export.volumeYears' : 'export.volume', { n: v.n, count: item.volumes.length, size: fmt.bytes(v.size), years: v.fromYear === v.toYear ? `${v.fromYear}` : `${v.fromYear}–${v.toYear}` })}</a>
                </Button>
              ))}
            </span>
          )}
        </>
      }
      trail={busy && <Badge tone="fox" icon={<Spinner />}>{t(`export.${item.state}`)}</Badge>}
    />
  )
}
