import { CheckIcon, SearchIcon } from 'lucide-react'
import { useId, useState, type KeyboardEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import type { Option } from '@/ui'

const fold = (s: string) => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase()

/** A searchable list that is open from the start, for the popovers of filters and bulk actions. */
export function PickList({ options, selected, onPick, label, loading, onCreate, multi }: {
  options: readonly Option[]
  selected: readonly string[]
  onPick: (value: string) => void
  label: string
  loading?: boolean
  onCreate?: (name: string) => void
  multi?: boolean
}) {
  const { t } = useTranslation()
  const id = useId()
  const [q, setQ] = useState('')
  const [active, setActive] = useState(0)
  const text = q.trim()
  const found = options.filter((o) => fold(o.label).includes(fold(text)))
  const create = onCreate && text !== '' && !options.some((o) => fold(o.label) === fold(text)) ? onCreate : undefined
  const count = found.length + (create ? 1 : 0)
  const current = Math.min(active, count - 1)
  const pick = (i: number) => {
    const o = found[i]
    if (o) onPick(o.value)
    else if (create) create(text)
    if (!o || multi) setQ('')
  }
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const next = (current + (e.key === 'ArrowDown' ? 1 : -1) + count) % Math.max(count, 1)
      setActive(next)
      document.getElementById(`${id}-${next}`)?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
      e.preventDefault()
      if (count) pick(current)
    }
  }
  const row = (i: number, on: boolean) => ({
    id: `${id}-${i}`, role: 'option', 'aria-selected': on, onClick: () => pick(i), onPointerMove: i === current ? undefined : () => setActive(i),
    className: cn('flex min-h-11 cursor-pointer items-center gap-2.5 rounded-sm px-2.5 text-sm md:min-h-9', i === current && 'bg-hover'),
  })
  return (
    <div className="flex flex-col gap-1.5">
      {(options.length > 7 || onCreate) && (
        <span className="relative">
          <SearchIcon aria-hidden className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-ink-3" />
          <input
            value={q}
            onChange={(e) => {
              setQ(e.target.value)
              setActive(0)
            }}
            onKeyDown={onKeyDown}
            role="combobox"
            aria-expanded
            aria-controls={id}
            aria-activedescendant={count ? `${id}-${current}` : undefined}
            aria-label={label}
            placeholder={label}
            autoComplete="off"
            className="h-11 w-full rounded-sm bg-press pr-3 pl-9 text-base outline-none placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-fox md:h-9 md:text-sm"
          />
        </span>
      )}
      <ul
        id={id}
        role="listbox"
        aria-label={label}
        aria-multiselectable={multi || undefined}
        tabIndex={options.length > 7 || onCreate ? -1 : 0}
        aria-activedescendant={count ? `${id}-${current}` : undefined}
        onKeyDown={onKeyDown}
        className="-mx-1 max-h-72 overflow-y-auto overscroll-contain rounded-sm px-1"
      >
        {found.map((o, i) => (
          <li key={o.value} {...row(i, selected.includes(o.value))}>
            {o.color && <span aria-hidden className="size-2 shrink-0 rounded-[2px]" style={{ background: o.color }} />}
            <span className="min-w-0 flex-1 truncate">{o.label}</span>
            {o.hint !== undefined && <span className="num max-w-[45%] shrink-0 truncate text-xs text-ink-2">{o.hint}</span>}
            <CheckIcon aria-hidden className={cn('size-4 shrink-0 text-fox-text', !selected.includes(o.value) && 'invisible')} strokeWidth={2.5} />
          </li>
        ))}
        {create && <li {...row(found.length, false)}>{t('createNamed', { name: text })}</li>}
      </ul>
      {count === 0 && <p className="px-2.5 py-2 text-sm text-ink-2">{loading ? t('loading') : t('noMatches')}</p>}
    </div>
  )
}
