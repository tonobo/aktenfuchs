import { useQuery } from '@tanstack/react-query'
import {
  ArchiveIcon, CalendarIcon, CoinsIcon, FileTypeIcon, FolderIcon, SlidersHorizontalIcon, InboxIcon, TagIcon, Trash2Icon, UserRoundIcon, UsersIcon, BuildingIcon,
} from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries } from '@/api'
import { setScope, useScope } from '@/app/scope'
import { useMe } from '@/app/session'
import { NoAiIcon, useCategoryName, useTenantColor } from '@/components/document'
import { useFormat } from '@/lib/format'
import { useIsWide } from '@/lib/store'
import { Button, Chip, Combobox, Field, FilterChip, Input, MultiCombobox, Popover, Select, Sheet, Switch } from '@/ui'
import { categoryOptions, correspondentOptions, countFilters, MIME, MIME_KINDS, mimeKind, NO_FILTER, parseAmount, periodLabel, PRESETS, presetRange, SOURCES, tagOptions, type Filter, type MimeKind, type Source } from './model'
import { PickList } from './pick-list'

export type FilterProps = {
  filter: Filter
  onChange: (patch: Partial<Filter>) => void
  /** Chips of the page itself, in front of the others. */
  children?: ReactNode
  /** Documents that match, for the button that closes the sheet on phones. */
  total?: number
}

function useVocabulary(filter: Filter) {
  const scope = useScope()
  const { tenants } = useMe()
  const nameOf = useCategoryName()
  const tags = useQuery(queries.tags(scope))
  const correspondents = useQuery(queries.correspondents(scope))
  const categories = useQuery(queries.categories(scope))
  return {
    owners: tenants.filter((x) => x.kind !== 'virtual').map((x) => ({ value: x.id, label: x.name, color: x.color })),
    tags: tagOptions(tags.data?.items ?? [], tenants),
    correspondents: correspondentOptions(correspondents.data?.items ?? [], filter.correspondent),
    categories: categoryOptions(categories.data?.items ?? [], nameOf, filter.category),
    loading: tags.isPending || correspondents.isPending || categories.isPending,
  }
}
type Vocabulary = ReturnType<typeof useVocabulary>

export function usePeriodLabel() {
  const { t } = useTranslation('archive')
  const format = useFormat()
  return (range: { from?: string; to?: string }) =>
    periodLabel(range, format, { from: (date) => t('filter.since', { date }), to: (date) => t('filter.until', { date }) })
}

/** What the filters say, for the chips of both layouts. */
function useLabels(filter: Filter, words: Vocabulary) {
  const { t } = useTranslation('archive')
  const { money } = useFormat()
  const period = usePeriodLabel()
  const { amountMin: min, amountMax: max } = filter
  const kind = mimeKind(filter.mime)
  const missing = words.loading ? t('loading') : t('filter.unknown')
  return {
    missing,
    correspondent: filter.correspondent && (words.correspondents.find((o) => o.value === filter.correspondent)?.label ?? missing),
    category: filter.category && (words.categories.find((o) => o.value === filter.category)?.label ?? missing),
    period: period(filter),
    amount: min && max ? `${money(min)} – ${money(max)}` : min ? t('filter.since', { date: money(min) }) : max ? t('filter.until', { date: money(max) }) : '',
    mime: filter.mime && (kind ? t(`filter.mime.${kind}`) : filter.mime),
    source: filter.source && t(`domain:source.${filter.source}`),
  }
}

/**
 * The filters of archive and search. The page keeps them in the URL. The owner is
 * the choice of the sidebar, so both always agree.
 */
export function FilterBar(props: FilterProps) {
  const words = useVocabulary(props.filter)
  return useIsWide() ? <WideBar {...props} words={words} /> : <PhoneBar {...props} words={words} />
}

function WideBar({ filter, onChange, children, words }: FilterProps & { words: Vocabulary }) {
  const { t } = useTranslation('archive')
  const scope = useScope()
  const label = useLabels(filter, words)
  const owner = words.owners.find((o) => o.value === scope)
  const one = (v: string, current: string | undefined) => (v === current ? undefined : v)
  const tags = filter.tag ?? []
  const [first] = tags.flatMap((id) => words.tags.find((o) => o.value === id)?.label ?? [])
  return (
    <div role="group" aria-label={t('filter.title')} className="mb-5 flex flex-wrap gap-2">
      {children}
      {words.owners.length > 1 && (
        <Pick active={Boolean(owner)} icon={owner ? <span className="h-3.5 w-1.5 rounded-[2px]" style={{ background: owner.color }} /> : <UserRoundIcon />} label={owner?.label ?? t('filter.owner')} onClear={() => setScope(null)}>
          {(close) => <PickList label={t('filter.owner')} options={words.owners} selected={scope ? [scope] : []} onPick={(v) => { setScope(v === scope ? null : v); close() }} />}
        </Pick>
      )}
      <Pick active={tags.length > 0} icon={<TagIcon />} label={tags.length ? `${first ?? label.missing}${tags.length > 1 ? ` +${tags.length - 1}` : ''}` : t('filter.tags')} onClear={() => onChange({ tag: undefined })}>
        {() => <PickList multi label={t('filter.tags')} loading={words.loading} options={words.tags} selected={tags} onPick={(v) => onChange({ tag: list(tags.includes(v) ? tags.filter((x) => x !== v) : [...tags, v]) })} />}
      </Pick>
      <Pick active={Boolean(filter.correspondent)} icon={<BuildingIcon />} label={label.correspondent || t('filter.correspondent')} onClear={() => onChange({ correspondent: undefined })}>
        {(close) => <PickList label={t('filter.correspondent')} loading={words.loading} options={words.correspondents} selected={list([filter.correspondent]) ?? []} onPick={(v) => { onChange({ correspondent: one(v, filter.correspondent) }); close() }} />}
      </Pick>
      <Pick active={Boolean(filter.category)} icon={<FolderIcon />} label={label.category || t('filter.category')} onClear={() => onChange({ category: undefined })}>
        {(close) => <PickList label={t('filter.category')} loading={words.loading} options={words.categories} selected={list([filter.category]) ?? []} onPick={(v) => { onChange({ category: one(v, filter.category) }); close() }} />}
      </Pick>
      <Pick active={Boolean(label.period)} icon={<CalendarIcon />} label={label.period || t('filter.period')} onClear={() => onChange({ from: undefined, to: undefined })} className="w-88!">
        {(close) => <PeriodFields filter={filter} onChange={onChange} onDone={close} />}
      </Pick>
      <Pick active={Boolean(label.amount)} icon={<CoinsIcon />} label={label.amount || t('filter.amount')} onClear={() => onChange({ amountMin: undefined, amountMax: undefined })}>
        {(close) => <AmountFields filter={filter} onChange={onChange} onDone={close} />}
      </Pick>
      <Pick active={Boolean(filter.mime)} icon={<FileTypeIcon />} label={label.mime || t('filter.type')} onClear={() => onChange({ mime: undefined })}>
        {(close) => <PickList label={t('filter.type')} options={MIME_KINDS.map((k) => ({ value: MIME[k], label: t(`filter.mime.${k}`) }))} selected={list([filter.mime]) ?? []} onPick={(v) => { onChange({ mime: one(v, filter.mime) }); close() }} />}
      </Pick>
      <Pick active={Boolean(filter.source)} icon={<InboxIcon />} label={label.source || t('filter.source')} onClear={() => onChange({ source: undefined })}>
        {(close) => <PickList label={t('filter.source')} options={SOURCES.map((k) => ({ value: k, label: t(`domain:source.${k}`) }))} selected={list([filter.source]) ?? []} onPick={(v) => { onChange({ source: v === filter.source ? undefined : (v as Source) }); close() }} />}
      </Pick>
      <Toggles filter={filter} onChange={onChange} />
      {countFilters(filter) + (scope ? 1 : 0) > 1 && <Button variant="quiet" size="sm" className="text-ink-2" onClick={() => { onChange(NO_FILTER); setScope(null) }}>{t('filter.clear')}</Button>}
    </div>
  )
}

const list = (values: (string | undefined)[]) => {
  const out = values.filter((v) => v !== undefined)
  return out.length ? out : undefined
}

function Pick({ active, icon, label, onClear, className, children }: { className?: string; active: boolean; icon: ReactNode; label: string; onClear: () => void; children: (close: () => void) => ReactNode }) {
  const { t } = useTranslation('archive')
  const [open, setOpen] = useState(false)
  const close = () => setOpen(false)
  return (
    <Popover open={open} onOpenChange={setOpen} className={className} trigger={<FilterChip active={active} icon={icon} className="max-w-60"><span className="truncate">{label}</span></FilterChip>}>
      {children(close)}
      {active && <Button variant="quiet" size="sm" block className="mt-2 text-ink-2" onClick={() => { onClear(); close() }}>{t('filter.remove')}</Button>}
    </Popover>
  )
}

// Own documents and those of others exclude each other.
const onlyOwn = (on: boolean): Partial<Filter> => ({ own: on ? 1 : undefined, ...(on ? { shared: undefined } : {}) })
const withMe = (on: boolean): Partial<Filter> => ({ shared: on ? 'with_me' : undefined, ...(on ? { own: undefined } : {}) })

/** The filters that are only on or off. */
function Toggles({ filter, onChange }: FilterProps) {
  const { t } = useTranslation('archive')
  return (
    <>
      <FilterChip active={filter.own === 1} icon={<ArchiveIcon />} onClick={() => onChange(onlyOwn(!filter.own))}>{t('filter.own')}</FilterChip>
      <FilterChip active={filter.shared === 'with_me'} icon={<UsersIcon />} onClick={() => onChange(withMe(filter.shared !== 'with_me'))}>{t('filter.withMe')}</FilterChip>
      <FilterChip active={filter.shared === 'by_me'} icon={<UsersIcon />} onClick={() => onChange({ shared: filter.shared === 'by_me' ? undefined : 'by_me' })}>{t('filter.byMe')}</FilterChip>
      <FilterChip active={filter.ai === 'none'} icon={<NoAiIcon />} onClick={() => onChange({ ai: filter.ai ? undefined : 'none' })}>{t('domain:noAi')}</FilterChip>
      <FilterChip active={filter.status === 'trashed'} icon={<Trash2Icon />} onClick={() => onChange({ status: filter.status === 'trashed' ? undefined : 'trashed' })}>{t('filter.trash')}</FilterChip>
    </>
  )
}

// ----- phone -----

/** One button for everything, what is on as chips to remove, then the quick switches. */
function PhoneBar({ filter, onChange, children, total, words }: FilterProps & { words: Vocabulary }) {
  const { t } = useTranslation('archive')
  const [open, setOpen] = useState(false)
  const scope = useScope()
  const label = useLabels(filter, words)
  const owner = words.owners.find((o) => o.value === scope)
  const ownerColor = useTenantColor(scope ?? '')
  const count = countFilters(filter) + (owner ? 1 : 0)
  const on: [string, string, () => void, string?][] = [
    ...(owner ? [['owner', owner.label, () => setScope(null), ownerColor] satisfies [string, string, () => void, string]] : []),
    ...(filter.tag ?? []).map((id): [string, string, () => void, string?] => {
      const o = words.tags.find((x) => x.value === id)
      return [id, o?.label ?? label.missing, () => onChange({ tag: list((filter.tag ?? []).filter((x) => x !== id)) }), o?.color]
    }),
    ...(label.correspondent ? [['correspondent', label.correspondent, () => onChange({ correspondent: undefined })] satisfies [string, string, () => void]] : []),
    ...(label.category ? [['category', label.category, () => onChange({ category: undefined })] satisfies [string, string, () => void]] : []),
    ...(label.period ? [['period', label.period, () => onChange({ from: undefined, to: undefined })] satisfies [string, string, () => void]] : []),
    ...(label.amount ? [['amount', label.amount, () => onChange({ amountMin: undefined, amountMax: undefined })] satisfies [string, string, () => void]] : []),
    ...(label.mime ? [['mime', label.mime, () => onChange({ mime: undefined })] satisfies [string, string, () => void]] : []),
    ...(label.source ? [['source', label.source, () => onChange({ source: undefined })] satisfies [string, string, () => void]] : []),
  ]
  return (
    <div className="mb-3">
      <div role="group" aria-label={t('filter.title')} className="-mx-4 flex items-center gap-2 overflow-x-auto px-4 pb-1 [scrollbar-width:none]">
        <FilterChip active={count > 0} icon={<SlidersHorizontalIcon />} aria-pressed={undefined} aria-haspopup="dialog" onClick={() => setOpen(true)}>
          {t('filter.title')}
          {count > 0 && <span className="num">{count}</span>}
        </FilterChip>
        {children}
        {on.map(([key, text, remove, color]) => <Chip key={key} color={color} onRemove={remove} removeLabel={t('filter.removeNamed', { name: text })} className="h-10! shrink-0 pl-3.5! text-sm!">{text}</Chip>)}
        <Toggles filter={filter} onChange={onChange} />
      </div>
      <Sheet
        open={open}
        onOpenChange={setOpen}
        title={t('filter.title')}
        footer={
          <>
            {count > 0 && <Button variant="quiet" onClick={() => { onChange(NO_FILTER); setScope(null) }}>{t('filter.clear')}</Button>}
            <Button variant="primary" className="ml-auto" onClick={() => setOpen(false)}>{total === undefined ? t('filter.show') : t('filter.showCount', { count: total })}</Button>
          </>
        }
      >
        <div className="flex flex-col gap-5">
          {words.owners.length > 1 && (
            <Field label={t('filter.owner')}>
              <Select value={scope ?? ''} onChange={(e) => setScope(e.target.value || null)}>
                <option value="">{t('filter.anyone')}</option>
                {words.owners.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
              </Select>
            </Field>
          )}
          <Field label={t('filter.tags')}><MultiCombobox options={words.tags} value={filter.tag ?? []} onChange={(v) => onChange({ tag: list(v) })} placeholder={t('filter.any')} loading={words.loading} /></Field>
          <Field label={t('filter.correspondent')}><Combobox options={words.correspondents} value={filter.correspondent ?? null} onChange={(v) => onChange({ correspondent: v ?? undefined })} placeholder={t('filter.any')} loading={words.loading} /></Field>
          <Field label={t('filter.category')}>
            <Select value={filter.category ?? ''} onChange={(e) => onChange({ category: e.target.value || undefined })}>
              <option value="">{t('filter.any')}</option>
              {words.categories.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </Select>
          </Field>
          <fieldset><legend className="mb-1.5 text-sm font-semibold">{t('filter.period')}</legend><PeriodFields filter={filter} onChange={onChange} /></fieldset>
          <fieldset><legend className="mb-1.5 text-sm font-semibold">{t('filter.amount')}</legend><AmountFields filter={filter} onChange={onChange} /></fieldset>
          <Field label={t('filter.type')}>
            <Select value={mimeKind(filter.mime) ?? ''} onChange={(e) => onChange({ mime: e.target.value ? MIME[e.target.value as MimeKind] : undefined })}>
              <option value="">{t('filter.any')}</option>
              {MIME_KINDS.map((k) => <option key={k} value={k}>{t(`filter.mime.${k}`)}</option>)}
            </Select>
          </Field>
          <Field label={t('filter.source')}>
            <Select value={filter.source ?? ''} onChange={(e) => onChange({ source: (e.target.value || undefined) as Source | undefined })}>
              <option value="">{t('filter.any')}</option>
              {SOURCES.map((k) => <option key={k} value={k}>{t(`domain:source.${k}`)}</option>)}
            </Select>
          </Field>
          <div>
            <Switch label={t('filter.own')} checked={filter.own === 1} onCheckedChange={(v) => onChange(onlyOwn(v))} />
            <Switch label={t('filter.withMe')} checked={filter.shared === 'with_me'} onCheckedChange={(v) => onChange(withMe(v))} />
            <Switch label={t('filter.byMe')} checked={filter.shared === 'by_me'} onCheckedChange={(v) => onChange({ shared: v ? 'by_me' : undefined })} />
            <Switch label={t('domain:noAi')} checked={filter.ai === 'none'} onCheckedChange={(v) => onChange({ ai: v ? 'none' : undefined })} />
            <Switch label={t('filter.trash')} checked={filter.status === 'trashed'} onCheckedChange={(v) => onChange({ status: v ? 'trashed' : undefined })} />
          </div>
        </div>
      </Sheet>
    </div>
  )
}

// ----- ranges -----

type RangeProps = FilterProps & { onDone?: () => void }

function PeriodFields({ filter, onChange, onDone }: RangeProps) {
  const { t } = useTranslation('archive')
  return (
    <div className="flex flex-col gap-3">
      <div className="grid grid-cols-2 gap-1.5">
        {PRESETS.map((p) => {
          const range = presetRange(p)
          const on = filter.from === range.from && filter.to === range.to
          return <FilterChip key={p} active={on} className="justify-center" onClick={() => { onChange(on ? { from: undefined, to: undefined } : range); onDone?.() }}>{t(`filter.preset.${p}`)}</FilterChip>
        })}
      </div>
      <div className="grid grid-cols-2 gap-2">
        <Field label={t('filter.from')}><Input type="date" value={filter.from ?? ''} max={filter.to} onChange={(e) => onChange({ from: e.target.value || undefined })} /></Field>
        <Field label={t('filter.to')}><Input type="date" value={filter.to ?? ''} min={filter.from} onChange={(e) => onChange({ to: e.target.value || undefined })} /></Field>
      </div>
    </div>
  )
}

function AmountFields({ filter, onChange, onDone }: RangeProps) {
  const { t } = useTranslation('archive')
  return (
    <form className="grid grid-cols-2 gap-2" onSubmit={(e) => { e.preventDefault(); onDone?.() }}>
      <AmountInput label={t('filter.amountMin')} value={filter.amountMin} onChange={(amountMin) => onChange({ amountMin })} />
      <AmountInput label={t('filter.amountMax')} value={filter.amountMax} onChange={(amountMax) => onChange({ amountMax })} />
      <button type="submit" hidden />
    </form>
  )
}

function AmountInput({ label, value, onChange }: { label: string; value?: string; onChange: (v: string | undefined) => void }) {
  const { t, i18n } = useTranslation('archive')
  const shown = value && i18n.language === 'de' ? value.replace('.', ',') : (value ?? '')
  const [draft, setDraft] = useState<string | null>(null)
  const text = draft ?? shown
  const wrong = draft !== null && draft.trim() !== '' && parseAmount(draft) === undefined
  return (
    <Field label={label} error={wrong ? t('filter.amountWrong') : undefined}>
      <Input
        inputMode="decimal"
        autoComplete="off"
        placeholder="0,00"
        value={text}
        onChange={(e) => {
          setDraft(e.target.value)
          const amount = parseAmount(e.target.value)
          if (amount !== undefined || e.target.value.trim() === '') onChange(amount)
        }}
        onBlur={() => !wrong && setDraft(null)}
      />
    </Field>
  )
}
