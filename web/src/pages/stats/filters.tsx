import { ChevronDownIcon, UsersIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { setScope, useScope } from '@/app/scope'
import { useMe } from '@/app/session'
import { TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Button, Dialog, Field, FilterChip, Input, Menu, MenuRadio } from '@/ui'
import { presetRange, type Period, type Preset } from './data'

export type StatsFilter = { from?: string; to?: string; own?: true }

/** One row above all charts; it applies to every number below it that does not say otherwise. */
export function Filters({ period, own, owners: choice, onChange }: { period: Period; own: boolean; owners: boolean; onChange: (next: StatsFilter) => void }) {
  const { t } = useTranslation('stats')
  const { date } = useFormat()
  const { tenants } = useMe()
  const scope = useScope()
  const [custom, setCustom] = useState(false)
  const owners = tenants.filter((x) => x.kind !== 'virtual')
  const owner = owners.find((x) => x.id === scope)
  const keepOwn = own ? { own: true as const } : {}
  const pick = (preset: Preset) => {
    if (preset === 'custom') setCustom(true)
    else onChange({ ...(preset === 'last12' ? {} : presetRange(preset)), ...keepOwn })
  }
  const name = period.preset === 'custom' ? `${date(period.from)} – ${date(period.to)}` : t(`period.${period.preset}`)
  return (
    <div role="group" aria-label={t('filters')} className="flex flex-wrap gap-2">
      <Menu align="start" trigger={<FilterChip aria-pressed={undefined}>{name}<ChevronDownIcon aria-hidden /></FilterChip>}>
        <MenuRadio value={period.preset} onChange={pick} options={(['last12', 'thisYear', 'lastYear'] as Preset[]).map((p) => ({ value: p, label: t(`period.${p}`) }))} />
        <CustomItem active={period.preset === 'custom'} onSelect={() => setCustom(true)} />
      </Menu>
      {choice && owners.length > 1 && (
        <Menu
          align="start"
          trigger={<FilterChip aria-pressed={undefined} className="max-w-[14rem]">{owner ? <TenantLabel tenant={owner} /> : t('owner.all')}<ChevronDownIcon aria-hidden /></FilterChip>}
        >
          <MenuRadio
            value={scope ?? 'all'}
            onChange={(v) => setScope(v === 'all' ? null : v)}
            options={[{ value: 'all', label: t('owner.all'), icon: <UsersIcon /> }, ...owners.map((o) => ({ value: o.id, label: <TenantLabel tenant={o} /> }))]}
          />
        </Menu>
      )}
      {choice && <FilterChip active={own} title={t('ownHint')} onClick={() => onChange({ ...(period.preset === 'last12' ? {} : { from: period.from, to: period.to }), ...(own ? {} : { own: true }) })}>{t('own')}</FilterChip>}
      <CustomPeriod key={`${period.from}${period.to}${custom}`} open={custom} onOpenChange={setCustom} period={period} onChange={(range) => onChange({ ...range, ...keepOwn })} />
    </div>
  )
}

/** Not a plain radio item: choosing it again must open the dialog again. */
function CustomItem({ active, onSelect }: { active: boolean; onSelect: () => void }) {
  const { t } = useTranslation('stats')
  return <MenuRadio value={active ? 'custom' : ''} onChange={onSelect} options={[{ value: 'custom', label: t('period.custom') }]} />
}

function CustomPeriod({ open, onOpenChange, period, onChange }: { open: boolean; onOpenChange: (open: boolean) => void; period: Period; onChange: (range: { from: string; to: string }) => void }) {
  const { t } = useTranslation('stats')
  const [from, setFrom] = useState(period.from)
  const [to, setTo] = useState(period.to)
  const [tried, setTried] = useState(false)
  const id = useId()
  const wrong = !from || !to || from > to
  return (
    <Dialog size="sm" open={open} onOpenChange={onOpenChange} title={t('period.customTitle')} footer={<Button type="submit" form={id} variant="primary">{t('period.apply')}</Button>}>
      <form
        id={id}
        noValidate
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (wrong) return
          onChange({ from, to })
          onOpenChange(false)
        }}
      >
        <Field label={t('period.from')}><Input type="date" value={from} onChange={(e) => setFrom(e.target.value)} /></Field>
        <Field label={t('period.to')} error={tried && wrong ? t('period.wrong') : undefined}><Input type="date" value={to} onChange={(e) => setTo(e.target.value)} /></Field>
      </form>
    </Dialog>
  )
}
