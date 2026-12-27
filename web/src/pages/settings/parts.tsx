import { useMutation, useQueryClient, type QueryKey, type UseQueryResult } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ArrowLeftIcon, CheckIcon, ChevronRightIcon } from 'lucide-react'
import { createContext, use, useId, type ComponentProps, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError, type Tenant } from '@/api'
import { cn } from '@/lib/cn'
import { Banner, Button, errorText, Field, Section, Select, Skeleton, toast, toastError, useDocumentTitle } from '@/ui'
import type { AreaKey } from './areas'

// ----- frame -----

/** On phones an area is a page of its own, on wide screens it stands next to the menu. */
export const WideContext = createContext(false)

/** Heading of an area, or of one thing inside it when `back` is set. */
/** `backItem` is the thing in the area that this page belongs to. */
export function Area({ title, description, action, back, backItem, children }: { backItem?: { id: string; title: string }; title: string; description?: ReactNode; action?: ReactNode; back?: AreaKey; children: ReactNode }) {
  const { t } = useTranslation('settings')
  const wide = use(WideContext)
  useDocumentTitle(title)
  const Heading = wide ? 'h2' : 'h1'
  const backClass = 'mb-1 -ml-1 inline-flex min-h-11 items-center gap-1.5 self-start rounded-sm px-1 text-sm font-semibold text-ink-2 hover:text-ink'
  return (
    <div className="flex animate-rise flex-col">
      {back && backItem ? (
        <Link to="/settings/$section/$itemId" params={{ section: back, itemId: backItem.id }} search={{}} className={backClass}><ArrowLeftIcon aria-hidden className="size-4" />{backItem.title}</Link>
      ) : back ? (
        <Link to="/settings/$section" params={{ section: back }} className={backClass}><ArrowLeftIcon aria-hidden className="size-4" />{t(`area.${back}.title`)}</Link>
      ) : (
        !wide && <Link to="/settings" className={backClass}><ArrowLeftIcon aria-hidden className="size-4" />{t('title')}</Link>
      )}
      <header className="mb-8 flex flex-wrap items-start gap-x-6 gap-y-4">
        <div className="min-w-[min(100%,16rem)] flex-1">
          <Heading className={wide ? 'text-xl' : 'text-2xl'}>{title}</Heading>
          {description && <p className="mt-1.5 max-w-[60ch] text-sm text-ink-2">{description}</p>}
        </div>
        {action}
      </header>
      <div className="flex flex-col gap-12">{children}</div>
    </div>
  )
}

/** Loading, failed or there: every list and form of the settings goes through here. */
export function Loaded<T>({ query, children, rows = 3 }: { query: UseQueryResult<T>; children: (data: T) => ReactNode; rows?: number }) {
  const { t } = useTranslation('settings')
  if (query.data !== undefined) return <>{children(query.data)}</>
  if (query.error)
    return <Banner tone="danger" action={<Button size="sm" onClick={() => void query.refetch()}>{t('retry')}</Button>}>{errorText(query.error)}</Banner>
  return <div className="flex flex-col gap-3">{Array.from({ length: rows }, (_, i) => <Skeleton key={i} className="h-14" />)}</div>
}

// ----- lists -----

export const Rows = ({ children, label }: { children: ReactNode; label?: string }) => <ul aria-label={label} className="divide-y divide-line border-y border-line">{children}</ul>

/** One line of a list: what it is, what matters about it, and what one can do. */
export function Row({ lead, title, sub, trail }: { lead?: ReactNode; title: ReactNode; sub?: ReactNode; trail?: ReactNode }) {
  return (
    <li className="flex min-h-16 flex-wrap items-center gap-x-3 gap-y-2 py-3">
      {lead}
      <div className="min-w-[min(100%,10rem)] flex-1">
        <p className="font-semibold">{title}</p>
        {sub && <div className="text-sm text-ink-2">{sub}</div>}
      </div>
      {trail && <div className="ml-auto flex shrink-0 flex-wrap items-center gap-2">{trail}</div>}
    </li>
  )
}

const rowClass = '-mx-2 flex min-h-16 w-[calc(100%+1rem)] items-center gap-3 rounded-sm px-2 py-3 text-left transition-colors duration-150 hover:bg-hover active:bg-press'
type RowBody = { lead?: ReactNode; title: ReactNode; sub?: ReactNode; trail?: ReactNode }
const rowBody = ({ lead, title, sub, trail }: RowBody) => (
  <>
    {lead}
    <span className="min-w-0 flex-1">
      <span className="block font-semibold">{title}</span>
      {sub && <span className="block text-sm text-ink-2">{sub}</span>}
    </span>
    {trail}
    <ChevronRightIcon aria-hidden className="size-4 shrink-0 text-ink-2" />
  </>
)
/** A line that leads to a page about one thing. */
export const RowLink = ({ section, itemId, ...body }: RowBody & { section: AreaKey; itemId: string }) => (
  <li><Link to="/settings/$section/$itemId" params={{ section, itemId }} className={rowClass}>{rowBody(body)}</Link></li>
)
/** A line that opens a dialog. */
export const RowButton = ({ onClick, ...body }: RowBody & { onClick: () => void }) => (
  <li><button type="button" onClick={onClick} className={rowClass}>{rowBody(body)}</button></li>
)

/** The colour as an index tab, like everywhere else for owners. */
export const ColorTab = ({ color }: { color: string }) => <span aria-hidden className="h-7 w-2 shrink-0 rounded-[3px]" style={{ background: color }} />
export const Nothing = ({ children }: { children: ReactNode }) => <p className="border-y border-line py-4 text-sm text-ink-2">{children}</p>

// ----- form parts -----

/** One of a few options that need a sentence each. */
export function Choices<V extends string>({ label, value, onChange, options, hideLabel }: { label: string; value: V | null; onChange: (value: V) => void; options: { value: V; title: string; hint?: string; icon?: ReactNode }[]; hideLabel?: boolean }) {
  const name = useId()
  return (
    <fieldset>
      <legend className={cn('mb-2 text-sm font-semibold', hideLabel && 'sr-only')}>{label}</legend>
      <div className="flex flex-col divide-y divide-line overflow-hidden rounded-md border border-line bg-card">
        {options.map((o) => (
          <label key={o.value} className={cn('flex min-h-12 cursor-pointer items-start gap-3 px-3.5 py-3 transition-colors duration-150 has-focus-visible:outline-2 has-focus-visible:-outline-offset-2 has-focus-visible:outline-fox', o.value === value ? 'bg-fox-soft' : 'hover:bg-hover')}>
            <input type="radio" name={name} value={o.value} checked={o.value === value} onChange={() => onChange(o.value)} className="peer sr-only" />
            <span aria-hidden className={cn('mt-0.5 grid size-5 shrink-0 place-items-center rounded-full border-2', o.value === value ? 'border-fox bg-fox text-on-fox' : 'border-line-strong')}>
              {o.value === value && <CheckIcon className="size-3" strokeWidth={4} />}
            </span>
            <span className="min-w-0 flex-1 text-sm">
              <span className="block font-semibold">{o.title}</span>
              {o.hint && <span className="mt-0.5 block text-ink-2">{o.hint}</span>}
            </span>
            {o.icon && <span className="shrink-0 self-center text-ink-2 [&_svg]:size-5">{o.icon}</span>}
          </label>
        ))}
      </div>
    </fieldset>
  )
}

export const COLORS = { orange: '#d9571c', amber: '#d99a1c', olive: '#5f7f2e', green: '#2f7d64', blue: '#3b82a0', indigo: '#5b6fb5', violet: '#7d5ba6', pink: '#b8496b', brown: '#8a6a4a', grey: '#5f6b66' } as const

export function ColorPicker({ value, onChange }: { value: string; onChange: (color: string) => void }) {
  const { t } = useTranslation('settings')
  const name = useId()
  const known = Object.entries(COLORS)
  // A colour from an import stays selectable.
  const all: [string, string][] = known.some(([, c]) => c === value.toLowerCase()) ? known : [...known, ['own', value]]
  return (
    <fieldset>
      <legend className="mb-2 text-sm font-semibold">{t('color.label')}</legend>
      <div className="flex flex-wrap gap-2">
        {all.map(([key, c]) => {
          const on = c === value.toLowerCase() || key === 'own'
          return (
            <label key={key} title={t(`color.${key}`)} className={cn('touch grid size-9 cursor-pointer place-items-center rounded-full has-focus-visible:outline-2 has-focus-visible:outline-fox', on && 'ring-2 ring-ink')}>
              <input type="radio" name={name} className="sr-only" checked={on} onChange={() => onChange(c)} aria-label={t(`color.${key}`)} />
              <span aria-hidden className="size-7 rounded-full" style={{ background: c }} />
            </label>
          )
        })}
      </div>
    </fieldset>
  )
}

/** Whose settings to show. Hidden while there is only one answer. */
export function OwnerSelect({ tenants, value, onChange, label }: { tenants: Tenant[]; value: string; onChange: (id: string) => void; label?: string }) {
  const { t } = useTranslation('settings')
  if (tenants.length < 2) return null
  return (
    <Field label={label ?? t('owner')}>
      <Select value={value} onChange={(e) => onChange(e.target.value)} className="max-w-sm">
        {tenants.map((x) => <option key={x.id} value={x.id}>{x.name}</option>)}
      </Select>
    </Field>
  )
}

// ----- saving -----

/** Why the server refused the value of a field, if it did. */
export const refusal = (err: unknown, field: string): string | undefined => (err instanceof ApiError && err.status === 422 ? err.fields[field] : undefined)

/**
 * Runs a change: refreshes what it touched, says that it worked, and explains when it did not.
 * The form itself explains refused values of `fields`.
 */
export function useAct<V = void, R = unknown>(fn: (vars: V) => Promise<R>, opts: { refresh: QueryKey[]; done?: string | ((vars: V, result: R) => string); onDone?: (result: R, vars: V) => void; conflict?: string; fields?: readonly string[]; /** codes that the page itself answers */ silent?: readonly string[] }) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: fn,
    onSuccess: async (result, vars) => {
      await Promise.all(opts.refresh.map((queryKey) => client.invalidateQueries({ queryKey })))
      const title = typeof opts.done === 'function' ? opts.done(vars, result) : opts.done
      if (title) toast({ title, tone: 'success' })
      opts.onDone?.(result, vars)
    },
    onError: (err) => {
      if (opts.fields?.some((f) => refusal(err, f))) return
      if (err instanceof ApiError && opts.silent?.includes(err.code)) return
      if (opts.conflict && err instanceof ApiError && err.code === 'conflict') toast({ title: opts.conflict, tone: 'error', duration: 8000 })
      else toastError(err)
    },
  })
}

export const canEdit = (t: Pick<Tenant, 'role'>) => t.role === 'editor' || t.role === 'admin'
export const canManage = (t: Pick<Tenant, 'role'>) => t.role === 'admin'

/** A `Section` whose description keeps the full width next to an action, which matters on phones. */
export function Block({ description, children, ...rest }: ComponentProps<typeof Section>) {
  return (
    <Section {...rest}>
      {description && <p className="-mt-2 max-w-[62ch] text-sm text-ink-2">{description}</p>}
      {children}
    </Section>
  )
}
