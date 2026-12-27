import { CheckIcon, XIcon } from 'lucide-react'
import type { ComponentProps, ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'

type Tone = 'neutral' | 'fox' | 'spruce' | 'warn' | 'danger'
const tones: Record<Tone, string> = {
  neutral: 'bg-press text-ink',
  fox: 'bg-fox-soft text-fox-text',
  spruce: 'bg-spruce-soft text-spruce',
  warn: 'bg-warn-soft text-warn',
  danger: 'bg-danger-soft text-danger',
}

/** A short fact about something: never clickable. */
export function Badge({ tone = 'neutral', icon, children, className, title }: { tone?: Tone; icon?: ReactNode; children?: ReactNode; className?: string; title?: string }) {
  return (
    <span title={title} className={cn('inline-flex h-6 max-w-full items-center gap-1 rounded-[0.375rem] px-1.5 text-xs font-semibold [&_svg]:size-3.5 [&_svg]:shrink-0', tones[tone], className)}>
      {icon}
      {children && <span className="truncate">{children}</span>}
    </span>
  )
}

/** A tag or a chosen value. `color` paints the small mark in front; the text keeps full contrast. */
export function Chip({ color, icon, title, suggested, onPick, pickLabel, onRemove, removeLabel, children, className }: { color?: string; icon?: ReactNode; title?: string; suggested?: boolean; onPick?: () => void; pickLabel?: string; onRemove?: () => void; removeLabel?: string; children: ReactNode; className?: string }) {
  const { t } = useTranslation()
  return (
    <span title={title} className={cn('inline-flex h-7 max-w-full items-center gap-1.5 rounded-full border bg-card pl-2.5 text-xs font-medium', suggested ? 'border-dashed border-line-strong text-ink-2' : 'border-line text-ink', onRemove ? 'pr-1' : 'pr-2.5', className)}>
      {color && <span aria-hidden className="size-2 shrink-0 rounded-[2px]" style={{ background: color }} />}
      {icon && <span aria-hidden className="shrink-0 [&_svg]:size-3.5">{icon}</span>}
      {onPick ? <button type="button" onClick={onPick} aria-label={pickLabel} className="touch truncate hover:text-ink">{children}</button> : <span className="truncate">{children}</span>}
      {onRemove && (
        <button type="button" onClick={onRemove} aria-label={removeLabel ?? t('remove')} className="touch grid size-5 shrink-0 place-items-center rounded-full text-ink-2 hover:bg-press hover:text-ink">
          <XIcon className="size-3" strokeWidth={2.5} />
        </button>
      )}
    </span>
  )
}

/** A filter that is on or off, or opens a popover (`Popover trigger={<FilterChip …/>}`). */
export function FilterChip({ active, icon, children, className, ...rest }: ComponentProps<'button'> & { active?: boolean; icon?: ReactNode }) {
  return (
    <button
      type="button"
      aria-pressed={active}
      className={cn(
        'inline-flex h-10 shrink-0 items-center gap-1.5 rounded-full border px-3.5 text-sm font-medium whitespace-nowrap transition-colors duration-150 md:h-9 [&_svg]:size-4',
        active ? 'border-transparent bg-fox-soft text-fox-text' : 'border-line bg-card text-ink hover:border-line-strong',
        className,
      )}
      {...rest}
    >
      {active && !icon ? <CheckIcon strokeWidth={2.5} /> : icon}
      {children}
    </button>
  )
}
