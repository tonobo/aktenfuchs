import { CheckIcon, PlusIcon } from 'lucide-react'
import { Popover } from 'radix-ui'
import { useId, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { controlClass, useFieldProps } from './field'
import { Chip } from './chip'

export type Option = { value: string; label: string; hint?: ReactNode; color?: string }

type Common = {
  options: readonly Option[]
  placeholder?: string
  /** Names the control when no `Field` is around it. */
  label?: string
  /** Offers "create …" for text that matches no option. */
  onCreate?: (text: string) => void
  loading?: boolean
  disabled?: boolean
  className?: string
}

const fold = (s: string) => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase()

/** Picks one value. The text field shows its label and filters while typing. */
export function Combobox({ value, onChange, ...rest }: Common & { value: string | null; onChange: (value: string | null) => void }) {
  const selected = rest.options.find((o) => o.value === value)
  return <Base {...rest} selected={selected ? [selected.value] : []} text={selected?.label ?? ''} onPick={onChange} onClear={() => onChange(null)} />
}

/** Picks several values, shown as chips in front of the text field. */
export function MultiCombobox({ value, onChange, ...rest }: Common & { value: readonly string[]; onChange: (value: string[]) => void }) {
  const toggle = (v: string) => onChange(value.includes(v) ? value.filter((x) => x !== v) : [...value, v])
  const chosen = value.flatMap((v) => rest.options.find((o) => o.value === v) ?? [])
  return (
    <Base
      {...rest}
      multi
      selected={value}
      text=""
      onPick={toggle}
      onClear={() => value.length > 0 && onChange(value.slice(0, -1))}
      chips={chosen.map((o) => <Chip key={o.value} color={o.color} onRemove={() => toggle(o.value)}>{o.label}</Chip>)}
    />
  )
}

function Base({ options, placeholder, label, onCreate, loading, disabled, className, selected, text, multi, chips, onPick, onClear }: Common & {
  selected: readonly string[]
  text: string
  multi?: boolean
  chips?: ReactNode[]
  onPick: (value: string) => void
  onClear: () => void
}) {
  const { t } = useTranslation()
  const listId = useId()
  const box = useRef<HTMLDivElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const [open, setOpen] = useState(false)
  /** Null while the user has not typed: then the current value stays visible and all options are listed. */
  const [query, setQuery] = useState<string | null>(null)
  const [active, setActive] = useState(0)
  const field = useFieldProps()

  const q = (query ?? '').trim()
  const found = q ? options.filter((o) => fold(o.label).includes(fold(q))) : options
  const canCreate = Boolean(onCreate) && q !== '' && !options.some((o) => fold(o.label) === fold(q))
  const count = found.length + (canCreate ? 1 : 0)
  const current = Math.min(active, count - 1)

  const close = () => {
    setOpen(false)
    setQuery(null)
    setActive(0)
  }
  const pick = (index: number) => {
    const option = found[index]
    if (option) onPick(option.value)
    else if (canCreate) onCreate?.(q)
    else return
    if (multi) {
      setQuery(null)
      setActive(0)
      input.current?.focus()
    } else close()
  }
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      if (!open) return setOpen(true)
      const next = (current + (e.key === 'ArrowDown' ? 1 : -1) + count) % Math.max(count, 1)
      setActive(next)
      document.getElementById(`${listId}-${next}`)?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter' && open) {
      e.preventDefault()
      pick(current)
    } else if (e.key === 'Escape' && open) {
      e.stopPropagation()
      close()
    } else if (e.key === 'Backspace' && multi && !query) onClear()
  }

  return (
    <Popover.Root open={open} onOpenChange={(o) => (o ? setOpen(true) : close())}>
      <Popover.Anchor asChild>
        <div
          ref={box}
          onClick={() => input.current?.focus()}
          className={cn(controlClass, 'flex min-h-11 cursor-text flex-wrap items-center gap-1.5 py-[3px] focus-within:border-fox focus-within:outline-2 focus-within:outline-fox md:min-h-10', chips?.length && 'pl-1.5', disabled && 'pointer-events-none opacity-50', className)}
        >
          {chips}
          <input
            {...field}
            ref={input}
            role="combobox"
            aria-label={label}
            aria-expanded={open}
            aria-controls={open ? listId : undefined}
            aria-activedescendant={open && count > 0 ? `${listId}-${current}` : undefined}
            aria-autocomplete="list"
            autoComplete="off"
            disabled={disabled}
            placeholder={chips?.length ? undefined : placeholder}
            value={query ?? text}
            onChange={(e) => {
              // Deleting the whole text of a single value clears it.
              if (!multi && e.target.value === '' && text) onClear()
              setQuery(e.target.value)
              setActive(0)
              setOpen(true)
            }}
            onClick={() => setOpen(true)}
            onKeyDown={onKeyDown}
            onBlur={(e) => !box.current?.contains(e.relatedTarget) && close()}
            className="h-8 min-w-12 flex-1 bg-transparent outline-none placeholder:text-ink-3"
          />
        </div>
      </Popover.Anchor>
      <Popover.Portal>
        <Popover.Content
          align="start"
          sideOffset={6}
          collisionPadding={12}
          onOpenAutoFocus={(e) => e.preventDefault()}
          onCloseAutoFocus={(e) => e.preventDefault()}
          onInteractOutside={(e) => box.current?.contains(e.target as Node) && e.preventDefault()}
          // Keeps the focus, and with it the keyboard on phones, in the text field.
          onMouseDown={(e) => e.preventDefault()}
          className="z-50 max-h-[min(20rem,var(--radix-popover-content-available-height))] w-[var(--radix-popover-trigger-width)] min-w-56 animate-pop overflow-y-auto overscroll-contain rounded-md bg-card p-1.5 shadow-float"
        >
          <ul id={listId} role="listbox" aria-label={label ?? placeholder} aria-multiselectable={multi || undefined}>
            {found.map((o, i) => (
              <Row key={o.value} id={`${listId}-${i}`} active={i === current} selected={selected.includes(o.value)} onPick={() => pick(i)} onHover={() => setActive(i)}>
                {o.color && <span aria-hidden className="size-2 shrink-0 rounded-[2px]" style={{ background: o.color }} />}
                <span className="min-w-0 flex-1 truncate">{o.label}</span>
                {o.hint && <span className="shrink-0 text-xs text-ink-2">{o.hint}</span>}
              </Row>
            ))}
            {canCreate && (
              <Row id={`${listId}-${found.length}`} active={current === found.length} selected={false} onPick={() => pick(found.length)} onHover={() => setActive(found.length)}>
                <PlusIcon className="size-4 shrink-0 text-fox-text" />
                <span className="min-w-0 flex-1 truncate">{t('createNamed', { name: q })}</span>
              </Row>
            )}
          </ul>
          {count === 0 && <p className="px-3 py-2.5 text-sm text-ink-2">{loading ? t('loading') : t('noMatches')}</p>}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  )
}

function Row({ id, active, selected, onPick, onHover, children }: { id: string; active: boolean; selected: boolean; onPick: () => void; onHover: () => void; children: ReactNode }) {
  return (
    <li id={id} role="option" aria-selected={selected} onClick={onPick} onPointerMove={active ? undefined : onHover} className={cn('flex min-h-11 cursor-pointer items-center gap-2.5 rounded-sm px-3 text-sm md:min-h-9', active && 'bg-hover')}>
      {children}
      {selected && <CheckIcon className="size-4 shrink-0 text-fox-text" strokeWidth={2.5} />}
    </li>
  )
}
