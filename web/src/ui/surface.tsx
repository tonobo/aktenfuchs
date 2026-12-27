import { AlertTriangleIcon, CircleAlertIcon, InfoIcon } from 'lucide-react'
import type { ComponentProps, ReactNode } from 'react'
import { cn } from '@/lib/cn'

/** A white sheet of paper. Use it for things one can pick up, not as a box around everything. */
export function Card({ className, interactive, ...rest }: ComponentProps<'div'> & { interactive?: boolean }) {
  return <div className={cn('rounded-md bg-card shadow-card dark:ring-1 dark:ring-line', interactive && 'transition-shadow duration-200 hover:shadow-lift', className)} {...rest} />
}

/** Heading, optional explanation and rows that belong together, for settings and side panels. */
export function Section({ title, description, action, children, className }: { title: ReactNode; description?: ReactNode; action?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={cn('flex flex-col gap-4', className)}>
      <div className="flex items-start gap-4">
        <div className="min-w-0 flex-1">
          <h2 className="text-lg">{title}</h2>
          {description && <p className="mt-1 max-w-[62ch] text-sm text-ink-2">{description}</p>}
        </div>
        {action}
      </div>
      {children}
    </section>
  )
}

const bannerTones = {
  info: ['bg-press text-ink', InfoIcon],
  warn: ['bg-warn-soft text-warn', AlertTriangleIcon],
  danger: ['bg-danger-soft text-danger', CircleAlertIcon],
  fox: ['bg-fox-soft text-fox-text', InfoIcon],
} as const

/** Something about this page the user should know or act on. */
export function Banner({ tone = 'info', icon, title, children, action, className }: { tone?: keyof typeof bannerTones; icon?: ReactNode; title?: ReactNode; children?: ReactNode; action?: ReactNode; className?: string }) {
  const [cls, Icon] = bannerTones[tone]
  return (
    <div className={cn('flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md px-3.5 py-3 text-sm', cls, className)}>
      <span className="[&_svg]:size-[1.125rem]">{icon ?? <Icon aria-hidden />}</span>
      <div className="min-w-[12rem] flex-1">
        {title && <p className="font-semibold">{title}</p>}
        {children && <div className="text-ink">{children}</div>}
      </div>
      {action}
    </div>
  )
}

/** Tells people what belongs here and how to get it here. */
export function EmptyState({ art, title, children, action, className }: { art?: ReactNode; title: ReactNode; children?: ReactNode; action?: ReactNode; className?: string }) {
  return (
    <div className={cn('mx-auto flex max-w-md flex-col items-center px-4 py-12 text-center md:py-20', className)}>
      {art && <div className="mb-4 text-ink-3 [&>svg.lucide]:size-10">{art}</div>}
      <h2 className="text-xl">{title}</h2>
      {children && <div className="mt-2 text-ink-2">{children}</div>}
      {action && <div className="mt-6 flex flex-wrap justify-center gap-2">{action}</div>}
    </div>
  )
}

/** Stands in for content that is loading. Give it the size of what will appear. */
export function Skeleton({ className }: { className?: string }) {
  return <div aria-hidden className={cn('animate-shimmer rounded-sm bg-press', className)} />
}

export function Progress({ value, label, className }: { value: number | null; label: string; className?: string }) {
  return (
    <div role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={value ?? undefined} className={cn('h-1.5 overflow-hidden rounded-full bg-press', className)}>
      <div className={cn('h-full rounded-full bg-fox transition-[width] duration-300 ease-out', value === null && 'w-2/5 animate-shimmer')} style={value === null ? undefined : { width: `${Math.min(100, Math.max(0, value))}%` }} />
    </div>
  )
}

export function Kbd({ children }: { children: ReactNode }) {
  return <kbd className="inline-grid h-5.5 min-w-5.5 place-items-center rounded-[0.3125rem] border border-line bg-card px-1.5 font-sans text-xs font-medium text-ink-2">{children}</kbd>
}
