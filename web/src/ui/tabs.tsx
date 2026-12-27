import { Tabs as RTabs } from 'radix-ui'
import type { ReactNode } from 'react'
import { cn } from '@/lib/cn'

export type TabItem<V extends string> = { value: V; label: ReactNode; count?: number; content: ReactNode }

export function Tabs<V extends string>({ items, value, onChange, defaultValue, label, className }: { items: TabItem<V>[]; value?: V; onChange?: (value: V) => void; defaultValue?: V; label: string; className?: string }) {
  return (
    <RTabs.Root value={value} defaultValue={value === undefined ? (defaultValue ?? items[0]?.value) : undefined} onValueChange={(v) => onChange?.(v as V)} className={className}>
      <RTabs.List aria-label={label} className="flex gap-5 overflow-x-auto border-b border-line [scrollbar-width:none]">
        {items.map((i) => (
          <RTabs.Trigger
            key={i.value}
            value={i.value}
            className="-mb-px inline-flex h-11 shrink-0 items-center gap-1.5 border-b-2 border-transparent text-sm font-semibold text-ink-2 transition-colors duration-150 hover:text-ink focus-visible:-outline-offset-2 data-[state=active]:border-fox data-[state=active]:text-ink"
          >
            {i.label}
            {i.count !== undefined && i.count > 0 && <span className="num text-xs font-medium text-ink-3">{i.count}</span>}
          </RTabs.Trigger>
        ))}
      </RTabs.List>
      {items.map((i) => (
        <RTabs.Content key={i.value} value={i.value} className={cn('pt-4 focus-visible:outline-offset-4')}>{i.content}</RTabs.Content>
      ))}
    </RTabs.Root>
  )
}
