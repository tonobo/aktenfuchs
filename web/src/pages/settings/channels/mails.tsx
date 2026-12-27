import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDownIcon, PaperclipIcon, SearchIcon, SparklesIcon } from 'lucide-react'
import { useDeferredValue, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, infinite, keys, queries, type Channel, type ListedMail, type ListedSender, type MailChoices, type MailRule, type MailView } from '@/api'
import { useFormat } from '@/lib/format'
import { cn } from '@/lib/cn'
import { Badge, Banner, Button, ConfirmDialog, EmptyState, FilterChip, Input, Section, Segmented, Spinner, toast, toastError, toastUndo } from '@/ui'
import { LookAtMail } from './look'
import { Area, Loaded, Nothing, Row, Rows, useAct } from '../parts'

const VIEWS: MailView[] = ['take', 'unsure', 'leave', 'taken']
const PAGE = 40
const WAITS = ['ai_cap', 'ai_cap_total', 'ai_not_allowed', 'ai_own_cap', 'ai_own_failed', 'ai_own_off', 'ai_own_stopped']

/** The mails of one mailbox, and which of them come into the archive. */
export function ChooseMails({ channel }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  const choices = useQuery(queries.mailChoices(channel.id))
  const back = { id: channel.id, title: channel.name }
  const title = t('choose.title')
  if (choices.error instanceof ApiError && choices.error.code === 'not_found')
    return <Area back="channels" backItem={back} title={title}><EmptyState title={t('choose.notMine')}>{t('choose.notMineText')}</EmptyState></Area>
  return (
    <Area back="channels" backItem={back} title={title} description={t('choose.text')}>
      <Loaded query={choices} rows={5}>{(data) => <Choose channel={channel} choices={data} />}</Loaded>
    </Area>
  )
}

/** Counts and lists belong together, so every change loads all of them. */
function useChanged(channel: Channel) {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: keys.mails(channel.id) })
}

function Choose({ channel, choices }: { channel: Channel; choices: MailChoices }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const client = useQueryClient()
  const [view, setView] = useState<MailView>('take')
  const [typed, setTyped] = useState('')
  const q = useDeferredValue(typed.trim())
  const number = { take: choices.take, unsure: choices.unsure, leave: choices.leave, taken: choices.taken + choices.waiting + choices.failed }
  // The counts are asked for again and again while something is going on. The lists follow them.
  const counts = [choices.total, ...Object.values(number)].join()
  useEffect(() => {
    void client.invalidateQueries({ queryKey: keys.mails(channel.id), predicate: ({ queryKey }) => queryKey[2] !== 'choices' })
  }, [client, channel.id, counts])
  return (
    <div className="flex flex-col gap-8">
      {!choices.listed && (
        <p role="status" className="flex items-start gap-2 text-sm text-ink-2">
          <Spinner />
          <span>{choices.listedTo ? t('choose.listing', { count: choices.total, number: fmt.number(choices.total), date: fmt.date(choices.listedTo.slice(0, 10)) }) : t('choose.listingFirst')}</span>
        </p>
      )}
      <Take channel={channel} choices={choices} />
      <Judge channel={channel} choices={choices} />
      <Sift channel={channel} choices={choices} />
      <div className="flex flex-col gap-4">
        <div role="group" aria-label={t('choose.views')} className="-mx-4 flex gap-2 overflow-x-auto px-4 py-1 md:mx-0 md:flex-wrap md:px-0">
          {VIEWS.map((v) => <FilterChip key={v} active={view === v} onClick={() => setView(v)}>{t(`choose.view.${v}`)} <span className="text-ink-2">{fmt.number(number[v])}</span></FilterChip>)}
        </div>
        <div className="relative">
          <SearchIcon aria-hidden className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-ink-2" />
          <Input type="search" aria-label={t('choose.search')} placeholder={t('choose.search')} maxLength={200} className="pl-9" value={typed} onChange={(e) => setTyped(e.target.value)} />
        </div>
        <p className="text-sm text-ink-2">{t(`choose.viewText.${view}`)}</p>
        {view === 'leave' && choices.unsearched > 0 && <Banner tone="warn">{t('choose.unsearched', { count: choices.unsearched, number: fmt.number(choices.unsearched) })}</Banner>}
        {view === 'taken' ? <Taken channel={channel} choices={choices} q={q} /> : <Senders key={`${view}/${q}`} channel={channel} view={view} q={q} />}
      </div>
    </div>
  )
}

/** To see what becomes of the mails before all of them come. */
const FEW = 50

function Take({ channel, choices }: { channel: Channel; choices: MailChoices }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const [asking, setAsking] = useState<'all' | 'few'>()
  const take = useAct((latest?: number) => api.channelMails.take(channel.id, latest), {
    refresh: [keys.mails(channel.id)],
    done: (_v, { mails }) => t('choose.ordered', { count: mails, number: fmt.number(mails) }),
    onDone: () => setAsking(undefined),
  })
  const first = !choices.since
  const mails = { count: choices.take, number: fmt.number(choices.take) }
  return (
    <section className="flex flex-col gap-3 rounded-lg bg-press px-4 py-4">
      <h2 className="text-lg">{choices.take ? t('choose.fits', { ...mails, senders: t('choose.senders', { count: choices.senders, number: fmt.number(choices.senders) }) }) : t(first ? 'choose.fitsNone' : 'choose.fitsNoMore')}</h2>
      <p className="text-sm text-ink-2">{t(first ? 'choose.before' : 'choose.after')}</p>
      {choices.waiting > 0 && <p role="status" className="flex items-center gap-2 text-sm"><Spinner />{t('choose.waiting', { count: choices.waiting, number: fmt.number(choices.waiting) })}</p>}
      {(choices.take > 0 || first) && (
        <div className="flex flex-wrap gap-2">
          <Button variant="primary" onClick={() => setAsking('all')}>{choices.take ? t('choose.take', mails) : t('choose.start')}</Button>
          {first && choices.take > FEW && <Button onClick={() => setAsking('few')}>{t('choose.takeFew', { number: fmt.number(FEW) })}</Button>}
        </div>
      )}
      <ConfirmDialog
        open={asking !== undefined}
        onOpenChange={() => setAsking(undefined)}
        danger={false}
        busy={take.isPending}
        title={asking === 'few' ? t('choose.takeFewTitle', { number: fmt.number(FEW) }) : choices.take ? t('choose.takeTitle', mails) : t('choose.startTitle')}
        description={`${choices.take ? t('choose.takeText') : ''}${first ? ` ${t('choose.takeNew')}` : ''}`.trim()}
        confirmLabel={t(choices.take ? 'choose.takeIt' : 'choose.start')}
        onConfirm={() => take.mutate(asking === 'few' ? FEW : undefined)}
      />
    </section>
  )
}

function Judge({ channel, choices }: { channel: Channel; choices: MailChoices }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const judge = useAct((on: boolean) => api.channelMails.judge(channel.id, on), { refresh: [keys.mails(channel.id)] })
  const open = { count: choices.open, number: fmt.number(choices.open) }
  if (choices.noAi || (!choices.judging && !choices.open)) return null
  const icon = <SparklesIcon aria-hidden />
  if (!choices.judging)
    return <Banner icon={icon} title={t('choose.judgeTitle', open)} action={<Button size="sm" busy={judge.isPending} onClick={() => judge.mutate(true)}>{t('choose.judge')}</Button>}>{t('choose.judgeText')}</Banner>
  const off = <Button size="sm" variant="quiet" busy={judge.isPending} onClick={() => judge.mutate(false)}>{t('choose.judgeOff')}</Button>
  if (choices.waits && choices.open)
    return <Banner tone="warn" title={t('choose.judgeWaits', open)} action={off}>{t(`choose.waits.${WAITS.includes(choices.waits) ? choices.waits : 'other'}`)}</Banner>
  return <Banner icon={icon} action={off}>{choices.open ? t('choose.judging', open) : t('choose.judged')}</Banner>
}

/** Most of what is left out nobody has looked at. The AI can, sender by sender. */
function Sift({ channel, choices }: { channel: Channel; choices: MailChoices }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const sift = useAct(() => api.channelMails.judge(channel.id, true, true), { refresh: [keys.mails(channel.id)] })
  if (choices.noAi || !choices.judging || !choices.listed || !choices.unsifted) return null
  const senders = { count: choices.unsifted, number: fmt.number(choices.unsifted) }
  const icon = <SearchIcon aria-hidden />
  if (choices.sifting && choices.waits)
    return <Banner tone="warn" title={t('choose.sifting', senders)}>{t(`choose.waits.${WAITS.includes(choices.waits) ? choices.waits : 'other'}`)}</Banner>
  if (choices.sifting) return <Banner icon={icon}>{t('choose.sifting', senders)}</Banner>
  return <Banner icon={icon} title={t('choose.siftTitle')} action={<Button size="sm" busy={sift.isPending} onClick={() => sift.mutate()}>{t('choose.sift')}</Button>}>{t('choose.siftText', senders)}</Banner>
}

function Senders({ channel, view, q }: { channel: Channel; view: MailView; q: string }) {
  const { t } = useTranslation('settings')
  const senders = useQuery(queries.mailSenders(channel.id, view, q))
  const [shown, setShown] = useState(PAGE)
  return (
    <Loaded query={senders} rows={4}>
      {({ items }) => items.length === 0 ? <Nothing>{t(q ? 'choose.nothingFound' : `choose.none.${view}`)}</Nothing> : (
        <>
          <ul className="flex flex-col gap-3">{items.slice(0, shown).map((s) => <Sender key={s.sender} channel={channel} sender={s} view={view} q={q} />)}</ul>
          {items.length > shown && <Button className="self-center" onClick={() => setShown(shown + PAGE)}>{t('choose.more')}</Button>}
          {items.length <= shown && items.length >= 500 && <p className="text-sm text-ink-2">{t('choose.manySenders')}</p>}
        </>
      )}
    </Loaded>
  )
}

const RULES = ['always', 'content', 'never'] as const

function Sender({ channel, sender: s, view, q }: { channel: Channel; sender: ListedSender; view: MailView; q: string }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const [open, setOpen] = useState(false)
  const name = s.senderName || s.sender
  const from = s.addresses > 1 ? t('choose.addresses', { count: s.addresses - 1, number: fmt.number(s.addresses - 1), address: s.address }) : s.address
  const rule = useAct((action: MailRule | null) => api.channelMails.rule(channel.id, s.sender, action), {
    refresh: [keys.mails(channel.id)],
    onDone: ({ more, fewer }, action) => {
      const what = more ? t('choose.ruleMore', { count: more, number: fmt.number(more) }) : fewer ? t('choose.ruleFewer', { count: fewer, number: fmt.number(fewer) }) : t('choose.ruleSame')
      if (action !== s.rule) toastUndo(`${name}: ${what}`, () => rule.mutate(s.rule))
    },
  })
  const counts = (['take', 'unsure', 'leave', 'taken'] as const).filter((k) => s[k] > 0)
  return (
    <li className="flex flex-col gap-3 rounded-lg border border-line bg-card p-4">
      <div className="min-w-0">
        <p className="truncate font-semibold">{name}</p>
        {from !== name && <p className="truncate text-sm text-ink-2">{from}</p>}
      </div>
      <p className="flex flex-wrap gap-1.5">{counts.map((k) => <Badge key={k} tone={k === 'take' ? 'spruce' : 'neutral'}>{t(`choose.count.${k}`, { number: fmt.number(s[k]) })}</Badge>)}</p>
      {!open && <ul className="flex flex-col gap-0.5 text-sm text-ink-2">{s.subjects.map((x, i) => <li key={i} className="truncate">{x || t('mailbox.noSubject')}</li>)}</ul>}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <Segmented label={t('choose.ruleFor', { name })} value={s.rule ?? 'content'} onChange={(v) => rule.mutate(v === 'content' ? null : v)} options={RULES.map((v) => ({ value: v, label: t(`choose.rule.${v}`), title: t(`choose.ruleTitle.${v}`) }))} />
        <Button variant="quiet" size="sm" aria-expanded={open} aria-label={t(open ? 'choose.hideOf' : 'choose.showOf', { name })} icon={<ChevronDownIcon className={cn('transition-transform', open && 'rotate-180')} />} onClick={() => setOpen(!open)}>{t(open ? 'choose.hide' : 'choose.show')}</Button>
      </div>
      {open && <Mails channel={channel} view={view} sender={s.sender} several={s.addresses > 1} q={q} />}
    </li>
  )
}

function Mails({ channel, view, sender, several, q }: { channel: Channel; view: MailView | 'waiting' | 'failed'; sender?: string; several?: boolean; q: string }) {
  const { t } = useTranslation('settings')
  const mails = useInfiniteQuery(infinite.mails(channel.id, { choice: view, sender, q }))
  return (
    <Loaded query={mails} rows={3}>
      {({ pages }) => {
        const items = pages.flatMap((p) => p.items)
        return items.length === 0 ? <Nothing>{t(q ? 'choose.nothingFound' : 'choose.none.taken')}</Nothing> : (
          <>
            <ul className="flex flex-col divide-y divide-line border-t border-line">{items.map((m) => <Mail key={m.key} channel={channel} mail={m} withSender={!sender || !!several} />)}</ul>
            {mails.hasNextPage && <Button size="sm" className="self-start" busy={mails.isFetchingNextPage} onClick={() => void mails.fetchNextPage()}>{t('choose.more')}</Button>}
          </>
        )
      }}
    </Loaded>
  )
}

function Mail({ channel, mail: m, withSender }: { channel: Channel; mail: ListedMail; withSender: boolean }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const changed = useChanged(channel)
  const [busy, setBusy] = useState(false)
  const [looking, setLooking] = useState(false)
  const before = m.reason === 'you' && m.choice !== 'unsure' ? m.choice : null
  const subject = m.subject || t('mailbox.noSubject')
  const decide = async (to: 'take' | 'leave' | null, undo: boolean) => {
    setBusy(true)
    try {
      await api.channelMails.decide(channel.id, [m.key], to)
      await changed()
      if (undo) toastUndo(t(to === 'take' ? 'choose.nowTaken' : 'choose.nowLeft', { subject }), () => void decide(before, false))
    } catch (err) {
      toastError(err)
    } finally {
      setBusy(false)
    }
  }
  const actions = !m.takenAt && !m.ordered && !m.problem && (
    <>
      {m.choice !== 'take' && <Button size="sm" busy={busy} aria-label={t('choose.doTakeOne', { subject })} onClick={() => void decide('take', true)}>{t('choose.doTake')}</Button>}
      {m.choice !== 'leave' && <Button size="sm" variant="quiet" busy={busy} aria-label={t('choose.doLeaveOne', { subject })} onClick={() => void decide('leave', true)}>{t('choose.doLeave')}</Button>}
    </>
  )
  const why = m.takenAt ? null : m.problem ? t('choose.failed') : m.reason === 'model' ? t(`choose.verdict.${m.verdict ?? 'unsure'}`) : t(m.reason === 'sign' ? `choose.sign.${m.choice}` : `choose.reason.${m.reason}`)
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-2 py-3">
      <div className="min-w-[min(100%,14rem)] flex-1 text-sm">
        <button type="button" className="text-left font-medium wrap-anywhere underline decoration-line underline-offset-4 hover:decoration-current" aria-haspopup="dialog" onClick={() => setLooking(true)}>{subject}</button>
        <p className="text-ink-2">{withSender && `${m.senderName || m.sender} · `}{fmt.date(m.sentAt.slice(0, 10))}{why && ` · ${why}`}</p>
        {m.files.length > 0 && <p className="mt-0.5 flex items-start gap-1 text-ink-2"><PaperclipIcon aria-hidden className="mt-0.5 size-3.5 shrink-0" /><span className="min-w-0 wrap-anywhere">{fmt.list(m.files)}</span></p>}
      </div>
      {actions && <div className="flex gap-2">{actions}</div>}
      {m.problem && <Button size="sm" busy={busy} aria-label={t('choose.againOne', { subject })} onClick={() => void decide('take', false)}>{t('choose.again')}</Button>}
      {looking && <LookAtMail channel={channel.id} mail={m} onClose={() => setLooking(false)} footer={actions || undefined} />}
    </li>
  )
}

function Taken({ channel, choices, q }: { channel: Channel; choices: MailChoices; q: string }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const [undoing, setUndoing] = useState<MailChoices['batches'][number] | null>(null)
  const undo = useAct((id: string) => api.channelMails.undo(channel.id, id), {
    refresh: [keys.mails(channel.id), keys.documents()],
    onDone: ({ documents }) => { setUndoing(null); toast({ title: t('choose.undone', { count: documents, number: fmt.number(documents) }), tone: 'success' }) },
  })
  const mails = (n: number) => t('mailbox.mails', { count: n, number: fmt.number(n) })
  return (
    <div className="flex flex-col gap-8">
      {choices.failed > 0 && <Section title={t('choose.failedTitle')} description={t('choose.failedText')}><Mails channel={channel} view="failed" q={q} /></Section>}
      {choices.batches.length > 0 && (
        <Section title={t('choose.batches')}>
          <Rows>{choices.batches.map((b) => <Row key={b.id} title={mails(b.mails)} sub={fmt.dateTime(b.last)} trail={<Button size="sm" variant="quiet" aria-label={t('choose.undoOne', { mails: mails(b.mails), date: fmt.dateTime(b.last) })} onClick={() => setUndoing(b)}>{t('choose.undo')}</Button>} />)}</Rows>
        </Section>
      )}
      <Mails channel={channel} view="taken" q={q} />
      <ConfirmDialog open={undoing !== null} onOpenChange={(on) => !on && setUndoing(null)} busy={undo.isPending} title={t('choose.undoTitle', { mails: mails(undoing?.mails ?? 0) })} description={t('choose.undoText')} confirmLabel={t('choose.undo')} onConfirm={() => undoing && undo.mutate(undoing.id)} />
    </div>
  )
}
