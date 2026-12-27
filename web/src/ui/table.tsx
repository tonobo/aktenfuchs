import { ArrowDownIcon, ArrowUpIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { cn } from '@/lib/cn'

export type Column<Row> = {
  key: string
  header: ReactNode
  cell: (row: Row) => ReactNode
  align?: 'start' | 'end'
  /** Left out on narrow screens; put what matters into the first column there. */
  wideOnly?: boolean
  sortable?: boolean
  className?: string
}
export type Sort = { key: string; dir: 'asc' | 'desc' }

export function Table<Row>({ columns, rows, rowKey, caption, sort, onSort, rowClassName }: {
  columns: Column<Row>[]
  rows: readonly Row[]
  rowKey: (row: Row) => string
  /** Read by screen readers only. */
  caption: string
  sort?: Sort
  onSort?: (sort: Sort) => void
  rowClassName?: (row: Row) => string | undefined
}) {
  const cellClass = (c: Column<Row>) => cn('px-3 first:pl-0 last:pr-0', c.align === 'end' && 'num text-right', c.wideOnly && 'hidden md:table-cell', c.className)
  return (
    <div className="overflow-x-auto">
      <table className="w-full border-collapse text-sm">
        <caption className="sr-only">{caption}</caption>
        <thead>
          <tr className="border-b border-line-strong/50">
            {columns.map((c) => {
              const on = sort?.key === c.key
              const Icon = on && sort.dir === 'asc' ? ArrowUpIcon : ArrowDownIcon
              return (
                <th key={c.key} scope="col" aria-sort={on ? (sort.dir === 'asc' ? 'ascending' : 'descending') : undefined} className={cn(cellClass(c), 'h-10 text-left text-xs font-medium text-ink-2')}>
                  {c.sortable && onSort ? (
                    <button type="button" onClick={() => onSort({ key: c.key, dir: on && sort.dir === 'desc' ? 'asc' : 'desc' })} className={cn('group inline-flex h-10 items-center gap-1 hover:text-ink', c.align === 'end' && 'flex-row-reverse', on && 'text-ink')}>
                      {c.header}
                      <Icon aria-hidden className={cn('size-3.5', !on && 'opacity-0 group-hover:opacity-60')} />
                    </button>
                  ) : c.header}
                </th>
              )
            })}
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={rowKey(r)} className={cn('border-b border-line last:border-0', rowClassName?.(r))}>
              {columns.map((c) => <td key={c.key} className={cn(cellClass(c), 'py-3 align-middle')}>{c.cell(r)}</td>)}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
