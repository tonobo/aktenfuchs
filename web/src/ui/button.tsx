import { Slot } from 'radix-ui'
import type { ComponentProps, ReactNode } from 'react'
import { cn } from '@/lib/cn'
import { Spinner } from './spinner'

export type ButtonProps = ComponentProps<'button'> & {
  /** One `primary` per view: the thing most people came to do. */
  variant?: 'primary' | 'secondary' | 'quiet' | 'danger'
  size?: 'sm' | 'md' | 'lg'
  icon?: ReactNode
  /** Shows a spinner and blocks clicks, but keeps the width and the focus. */
  busy?: boolean
  block?: boolean
  /** Renders the single child (such as a `Link`) with the look of a button. */
  asChild?: boolean
}

const base =
  'relative inline-flex shrink-0 items-center justify-center gap-2 rounded-md font-semibold whitespace-nowrap select-none transition-[background-color,border-color,color,transform] duration-150 active:scale-[0.98] disabled:opacity-50 disabled:active:scale-100 [&_svg]:shrink-0'
const variants = {
  primary: 'bg-fox text-on-fox hover:bg-fox-hover',
  secondary: 'border border-line bg-card text-ink shadow-card hover:border-line-strong',
  quiet: 'text-ink hover:bg-hover active:bg-press',
  danger: 'bg-danger text-on-danger hover:bg-danger-hover',
}
const sizes = {
  sm: 'h-9 px-3 text-sm [&_svg]:size-4',
  md: 'h-11 px-4 text-sm md:h-10 [&_svg]:size-[1.125rem]',
  lg: 'h-13 px-6 text-base [&_svg]:size-5',
}

export function buttonClass({ variant = 'secondary', size = 'md', block }: Pick<ButtonProps, 'variant' | 'size' | 'block'> = {}) {
  return cn(base, variants[variant], sizes[size], block && 'w-full')
}

export function Button({ variant, size, icon, busy, block, asChild, className, children, onClick, type = 'button', ...rest }: ButtonProps) {
  const cls = cn(buttonClass({ variant, size, block }), className)
  if (asChild) return <Slot.Root className={cls} onClick={onClick} {...rest}>{children}</Slot.Root>
  return (
    <button type={type} className={cls} aria-busy={busy || undefined} aria-disabled={busy || undefined} onClick={busy ? (e) => e.preventDefault() : onClick} {...rest}>
      <span className={cn('inline-flex items-center gap-2', busy && 'opacity-0')}>
        {icon}
        {children}
      </span>
      {busy && <Spinner className="absolute" />}
    </button>
  )
}

export type IconButtonProps = Omit<ComponentProps<'button'>, 'aria-label'> & {
  /** Read by screen readers and shown as the native tooltip. */
  label: string
  size?: 'sm' | 'md'
  active?: boolean
}

export function IconButton({ label, size = 'md', active, className, type = 'button', ...rest }: IconButtonProps) {
  return (
    <button
      type={type}
      aria-label={label}
      title={label}
      aria-pressed={active}
      className={cn(
        'touch inline-grid shrink-0 place-items-center rounded-md transition-colors duration-150 hover:bg-hover active:bg-press disabled:opacity-40',
        size === 'sm' ? 'size-8 [&_svg]:size-4' : 'size-11 md:size-10 [&_svg]:size-5',
        active ? 'bg-fox-soft text-fox-text' : 'text-ink-2 hover:text-ink',
        className,
      )}
      {...rest}
    />
  )
}
