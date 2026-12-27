import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { BellPlusIcon, CalendarIcon, CheckIcon, PencilIcon, RotateCcwIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Deadline, type List } from '@/api'
import { flashFox } from '@/app/fox'
import { useScope } from '@/app/scope'
import { useMe } from '@/app/session'
import { TenantLabel } from '@/components/document'
import { cn } from '@/lib/cn'
import { daysUntil, useFormat } from '@/lib/format'
import { Fox } from '@/mascot'
import { Banner, Button, EmptyState, errorText, FilterChip, IconButton, Page, Section, Sheet, Skeleton, Tabs, toast, toastError, toastUndo } from '@/ui'
import { CalendarFeed } from './calendar'
import { groupDeadlines, paymentsWithin } from './group'
import { ReminderDialog, type ReminderTarget } from './reminder'

type Kind = Deadline['kind']
const KINDS: Kind[] = ['due', 'cancel_by', 'warranty', 'reminder']

export function DeadlinesPage() {
  const { t } = useTranslation('deadlines')
  const [tab, setTab] = useState<'open' | 'done'>('open')
  const [calendar, setCalendar] = useState(false)
  const [reminder, setReminder] = useState<{ open: boolean; serial: number; target?: ReminderTarget; edit?: Deadline }>({ open: false, serial: 0 })
  const remind = (target?: ReminderTarget, edit?: Deadline) => setReminder((r) => ({ open: true, serial: r.serial + 1, target, edit }))
  return (
    <Page
      title={t('title')}
      actions={
        <>
          <Button icon={<CalendarIcon />} onClick={() => setCalendar(true)}><span className="max-sm:sr-only">{t('calendar.button')}</span></Button>
          <Button variant="primary" icon={<BellPlusIcon />} onClick={() => remind()}>{t('reminder.button')}</Button>
        </>
      }
    >
      <Tabs
        label={t('title')}
        value={tab}
        onChange={setTab}
        items={[
          { value: 'open', label: t('tab.open'), content: <OpenList onRemind={remind} onEdit={(d) => remind({ id: d.documentId, title: d.documentTitle }, d)} /> },
          { value: 'done', label: t('tab.done'), content: <DoneList /> },
        ]}
      />
      <ReminderDialog key={reminder.serial} open={reminder.open} target={reminder.target} edit={reminder.edit} onOpenChange={(open) => setReminder((r) => ({ ...r, open }))} />
      <Sheet open={calendar} onOpenChange={setCalendar} title={t('calendar.title')} description={t('calendar.text')}><CalendarFeed /></Sheet>
    </Page>
  )
}

/** Deadlines of the owner chosen in the sidebar. */
function useDeadlines(done: boolean) {
  const scope = useScope()
  const query = useQuery(queries.deadlines({ done, tenant: scope }))
  return { ...query, items: query.data?.items }
}

function useSetDone() {
  const client = useQueryClient()
  const { t } = useTranslation('deadlines')
  const mutation = useMutation({
    scope: { id: 'deadlines' },
    mutationFn: ({ item, done }: { item: Deadline; done: boolean; silent?: boolean }) => api.deadlines.update(item.id, { done }),
    onMutate: async ({ item, done }) => {
      await client.cancelQueries({ queryKey: keys.deadlines() })
      const before = client.getQueriesData<List<Deadline>>({ queryKey: keys.deadlines() })
      for (const [key, data] of before) {
        if (!data) continue
        const filter = key[1] as { done?: boolean } | undefined
        const rest = data.items.filter((d) => d.id !== item.id)
        const items = filter?.done === undefined || filter.done === done ? [...rest, { ...item, done }] : rest
        client.setQueryData(key, { ...data, items, total: items.length })
      }
      return before
    },
    onSuccess: (_data, { item, done, silent }) => {
      if (silent) return
      if (!done) return void toast({ title: t('reopened'), tone: 'success' })
      flashFox('joy')
      toastUndo(t('doneToast', { title: item.documentTitle }), () => mutation.mutate({ item, done: false, silent: true }))
    },
    onError: (err, _vars, before) => {
      before?.forEach(([key, data]) => client.setQueryData(key, data))
      toastError(err)
    },
    onSettled: () => {
      void client.invalidateQueries({ queryKey: keys.deadlines() })
      void client.invalidateQueries({ queryKey: keys.tips() })
    },
  })
  return mutation.mutate
}

function OpenList({ onRemind, onEdit }: { onRemind: (target?: ReminderTarget) => void; onEdit: (item: Deadline) => void }) {
  const { t } = useTranslation('deadlines')
  const { list, money } = useFormat()
  const { items, error, refetch } = useDeadlines(false)
  const [kind, setKind] = useState<Kind | null>(null)
  const setDone = useSetDone()

  if (error) return <LoadError error={error} onRetry={() => void refetch()} />
  if (!items) return <Rows />
  if (!items.length)
    return (
      <EmptyState art={<Fox state="sleep" size={144} />} title={t('empty.title')} action={<Button icon={<BellPlusIcon />} onClick={() => onRemind()}>{t('reminder.button')}</Button>}>
        {t('empty.text')}
      </EmptyState>
    )
  const pay = paymentsWithin(items, 30)
  const kinds = KINDS.filter((k) => items.some((d) => d.kind === k))
  const shown = kinds.includes(kind as Kind) ? kind : null
  const groups = groupDeadlines(shown ? items.filter((d) => d.kind === shown) : items)
  return (
    <div className="flex flex-col gap-8">
      <div className="flex flex-col gap-4">
        {pay.count > 0 && (
          <p className="max-w-[62ch] text-base">
            {pay.sums.length ? t('payments', { count: pay.count, amount: list(pay.sums.map((s) => money(s.total, s.currency))) }) : t('paymentsOpen', { count: pay.count })}
          </p>
        )}
        {kinds.length > 1 && (
          <div role="group" aria-label={t('filter.label')} className="-mx-4 flex gap-2 overflow-x-auto px-4 [scrollbar-width:none] md:mx-0 md:px-0">
            <FilterChip active={!shown} onClick={() => setKind(null)}>{t('filter.all')}</FilterChip>
            {kinds.map((k) => <FilterChip key={k} active={shown === k} onClick={() => setKind(shown === k ? null : k)}>{t(`filter.${k}`)}</FilterChip>)}
          </div>
        )}
      </div>
      {groups.map((g) => (
        <Section key={g.key} title={<span className={cn(g.key === 'overdue' && 'text-danger')}>{t(`group.${g.key}`)}</span>} description={g.key === 'overdue' ? t('group.overdueText') : undefined}>
          <ul className="divide-y divide-line border-y border-line">
            {g.items.map((d) => <Row key={d.id} item={d} onDone={() => setDone({ item: d, done: true })} onRemind={() => onRemind({ id: d.documentId, title: d.documentTitle })} onEdit={d.kind === 'reminder' ? () => onEdit(d) : undefined} />)}
          </ul>
        </Section>
      ))}
    </div>
  )
}

const PAGE = 30

function DoneList() {
  const { t } = useTranslation('deadlines')
  const { items, error, refetch } = useDeadlines(true)
  const [limit, setLimit] = useState(PAGE)
  const setDone = useSetDone()
  if (error) return <LoadError error={error} onRetry={() => void refetch()} />
  if (!items) return <Rows />
  if (!items.length) return <EmptyState art={<CheckIcon />} title={t('emptyDone.title')}>{t('emptyDone.text')}</EmptyState>
  const sorted = [...items].sort((a, b) => b.date.localeCompare(a.date))
  return (
    <>
      <ul className="divide-y divide-line border-b border-line">
        {sorted.slice(0, limit).map((d) => <Row key={d.id} item={d} onReopen={() => setDone({ item: d, done: false })} />)}
      </ul>
      {sorted.length > limit && <Button className="mt-4" onClick={() => setLimit(limit + PAGE)}>{t('loadMore')}</Button>}
    </>
  )
}

function Row({ item, onDone, onReopen, onRemind, onEdit }: { item: Deadline; onDone?: () => void; onReopen?: () => void; onRemind?: () => void; onEdit?: () => void }) {
  const { t } = useTranslation('deadlines')
  const { tenants } = useMe()
  const { dateShort, inDays, money } = useFormat()
  const owner = tenants.find((x) => x.id === item.tenantId)
  const days = daysUntil(item.date)
  return (
    <li className="group flex items-start gap-3 py-3 md:items-center md:gap-4">
      {onDone ? (
        <button
          type="button"
          aria-label={t('markDone', { title: item.documentTitle, kind: t(`kind.${item.kind}`) })}
          title={t('done')}
          onClick={onDone}
          className="touch group/check mt-0.5 grid size-6 shrink-0 place-items-center rounded-full border-2 border-line-strong text-transparent transition-colors duration-150 hover:border-spruce hover:text-spruce md:mt-0"
        >
          <CheckIcon className="size-3.5" strokeWidth={3.5} />
        </button>
      ) : (
        <span aria-hidden className="mt-0.5 grid size-6 shrink-0 place-items-center rounded-full bg-spruce-soft text-spruce md:mt-0"><CheckIcon className="size-3.5" strokeWidth={3.5} /></span>
      )}
      <div className="flex min-w-0 flex-1 flex-col gap-x-6 md:flex-row md:items-center">
        <p className="num order-2 shrink-0 text-sm md:order-1 md:w-32">
          <span className="font-semibold">{dateShort(item.date)}</span>
          {/* The words carry the meaning, the colour only helps to find it. */}
          {onDone && <span aria-hidden className="whitespace-pre text-ink-2 md:hidden"> · </span>}
          {onDone && <span className={cn('md:block', days < 0 ? 'text-danger' : days <= 7 ? 'text-warn' : 'text-ink-2')}>{inDays(item.date)}</span>}
        </p>
        <div className="order-1 min-w-0 flex-1 md:order-2">
          <Link to="/documents/$documentId" params={{ documentId: item.documentId }} className="font-semibold hover:underline">{item.documentTitle}</Link>
          <p className="flex min-w-0 items-center gap-x-1.5 text-sm text-ink-2">
            <span className={cn(item.note ? 'truncate' : 'shrink-0')}>{item.note || t(`kind.${item.kind}`)}</span>
            {owner && tenants.length > 1 && <><span aria-hidden>·</span><TenantLabel tenant={owner} /></>}
          </p>
        </div>
      </div>
      {item.amount && <span className="num shrink-0 font-semibold whitespace-nowrap">{money(item.amount, item.currency)}</span>}
      {onEdit ? <IconButton label={t('reminder.edit', { title: item.documentTitle })} onClick={onEdit} className="-my-1"><PencilIcon /></IconButton>
        : onRemind && <IconButton label={t('reminder.for', { title: item.documentTitle })} onClick={onRemind} className="-my-1 max-md:hidden"><BellPlusIcon /></IconButton>}
      {onReopen && <IconButton label={t('reopen', { title: item.documentTitle })} onClick={onReopen} className="-my-1"><RotateCcwIcon /></IconButton>}
    </li>
  )
}

function Rows() {
  return <div className="flex flex-col gap-3 pt-2">{[0, 1, 2, 3, 4].map((i) => <Skeleton key={i} className="h-14" />)}</div>
}

function LoadError({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  const { t } = useTranslation('deadlines')
  return <Banner tone="danger" action={<Button size="sm" onClick={onRetry}>{t('retry')}</Button>}>{errorText(error)}</Banner>
}
