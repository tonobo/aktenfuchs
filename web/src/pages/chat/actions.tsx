import { Link } from '@tanstack/react-router'
import {
  ArchiveIcon, ArchiveRestoreIcon, BellIcon, CheckIcon, CircleAlertIcon, CircleHelpIcon, CopyIcon, FileStackIcon, HandshakeIcon, InboxIcon, LinkIcon, ListChecksIcon, PencilLineIcon,
  RefreshCwIcon, RotateCcwIcon, RotateCwIcon, ScissorsIcon, SendIcon, SparklesIcon, TagIcon, Trash2Icon, Undo2Icon, UnlinkIcon, UserMinusIcon, UsersIcon, XIcon, type LucideIcon,
} from 'lucide-react'
import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { ChatAction } from '@/api'
import { NoAiIcon } from '@/components/document'
import { cn } from '@/lib/cn'
import { Button, Card, Spinner } from '@/ui'
import { useDecisions, type Decision } from './decisions'

type Icon = LucideIcon | typeof NoAiIcon

/** By `kind` and `op`: the same op means different things for different tools. */
const icons: Record<string, Icon> = {
  'change_documents:tag': TagIcon,
  change_values: ListChecksIcon,
  file_documents: ArchiveIcon,
  'file_documents:unfile': InboxIcon,
  remove_documents: Trash2Icon,
  'remove_documents:restore': ArchiveRestoreIcon,
  share_documents: UsersIcon,
  'share_documents:unshare': UserMinusIcon,
  'share_documents:move': SendIcon,
  'share_documents:handover': HandshakeIcon,
  'share_documents:withdraw': Undo2Icon,
  process_documents: RefreshCwIcon,
  'process_documents:ai_on': SparklesIcon,
  'process_documents:ai_off': NoAiIcon,
  arrange_pages: FileStackIcon,
  'arrange_pages:pages': RotateCwIcon,
  'arrange_pages:split': ScissorsIcon,
  'arrange_pages:apart': ScissorsIcon,
  answer_proposal: FileStackIcon,
  'answer_proposal:duplicate_merge': CopyIcon,
  'answer_proposal:duplicate_refuse': CopyIcon,
  'answer_proposal:duplicate_separate': CopyIcon,
  'answer_proposal:handover_accept': HandshakeIcon,
  'answer_proposal:handover_decline': HandshakeIcon,
  set_reminder: BellIcon,
  link_documents: LinkIcon,
  'link_documents:unlink': UnlinkIcon,
  tag_document: TagIcon,
  create_reminder: BellIcon,
}

/**
 * Actions whose button says what it does. Nobody confirms them along with others, nor
 * those for which the server wants a look in every mode.
 */
const grave = new Set([
  'remove_documents:delete', 'share_documents:share', 'share_documents:permission', 'share_documents:unshare', 'share_documents:move', 'share_documents:handover', 'share_documents:withdraw',
  'process_documents:ai_on', 'process_documents:ai_off', 'answer_proposal:handover_accept', 'link_documents:link',
])

const nameOf = (a: ChatAction) => `${a.kind}:${a.op}`
const isGrave = (a: ChatAction) => a.ask || grave.has(nameOf(a))

/** What Fips has changed or wants to change after one question. `live`: the answer is still being written. */
export function Actions({ chatId, actions, live = false }: { chatId: string; actions: readonly ChatAction[]; live?: boolean }) {
  const { t } = useTranslation('chat')
  const { pending, decide } = useDecisions(chatId)
  if (!actions.length) return null
  const open = actions.filter((a) => a.state === 'open')
  const together = open.filter((a) => !isGrave(a))
  const all = together.length > 1
  return (
    <Card className="max-w-xl">
      <ul aria-label={t('action.list')} className="divide-y divide-line">
        {actions.map((a) => (
          <ActionRow key={a.id} action={a} live={live} blocked={Boolean(pending)} pending={pending?.ids.includes(a.id) ? pending.what : undefined} calm={all} onDecide={(what) => decide(what, a.id)} />
        ))}
      </ul>
      {all && (
        <div className="flex justify-end border-t border-line p-3">
          <Button variant="primary" className="max-sm:w-full" busy={pending?.what === 'confirm' && pending.ids.length > 1} disabled={pending && pending.ids.length === 1} onClick={() => decide('confirm', ...together.map((a) => a.id))}>
            {together.length === open.length ? t('action.all') : t('action.rest', { count: together.length })}
          </Button>
        </div>
      )}
    </Card>
  )
}

type Shown = ChatAction['state'] | 'some' | 'unclear'

/** What a row says, with the click that is on its way. */
function shownState(a: ChatAction, live: boolean, pending?: Decision['what']): Shown {
  // Of several, those that are through already say so.
  if (pending && (pending === 'undo' ? a.canUndo : a.state === 'open')) return ({ confirm: 'running', reject: 'rejected', undo: 'undoing' } as const)[pending]
  // After a reload nobody hears any more how it ends.
  if ((a.state === 'running' || a.state === 'undoing') && !live) return 'unclear'
  return a.state === 'done' && a.failed.length > 0 ? 'some' : a.state
}

const states: Record<Exclude<Shown, 'open'>, [LucideIcon | null, string]> = {
  running: [null, 'text-ink-2'],
  undoing: [null, 'text-ink-2'],
  unclear: [CircleHelpIcon, 'text-warn'],
  done: [CheckIcon, 'text-spruce'],
  some: [CircleAlertIcon, 'text-warn'],
  failed: [CircleAlertIcon, 'text-danger'],
  rejected: [XIcon, 'text-ink-2'],
  undone: [RotateCcwIcon, 'text-ink-2'],
}

function ActionRow({ action: a, live, blocked, pending, calm, onDecide }: { action: ChatAction; live: boolean; blocked: boolean; pending?: Decision['what']; calm: boolean; onDecide: (what: Decision['what']) => void }) {
  const { t, i18n } = useTranslation('chat')
  const id = useId()
  const name = nameOf(a)
  const ActionIcon = icons[name] ?? icons[a.kind] ?? PencilLineIcon
  const heading = `do.${a.kind}.${a.op || 'any'}`
  const known = i18n.exists(`chat:${heading}`)
  const yes = isGrave(a) && known ? t(heading) : t('action.yes')
  const state = shownState(a, live, pending)
  const [StateIcon, tone] = state === 'open' ? [null, ''] : states[state]
  const problems = useProblems(a, state)
  const more = a.count - a.documents.length
  // The buttons go away with the click, and the focus must not go with them.
  const decide = (what: Decision['what']) => {
    document.getElementById(id)?.focus({ preventScroll: true })
    onDecide(what)
  }
  return (
    <li id={id} tabIndex={-1} aria-busy={state === 'running' || state === 'undoing' || undefined} className="flex gap-3 p-4 outline-none">
      <ActionIcon aria-hidden className={cn('mt-0.5 size-5 shrink-0', state === 'rejected' || state === 'undone' ? 'text-ink-2' : 'text-fox-text')} />
      <div className="flex min-w-0 flex-1 flex-col gap-1.5">
        <div>
          <p className="text-sm text-ink-2">{known ? t(heading) : t('do.other')}</p>
          <p id={`${id}-what`} className={cn('font-medium', (state === 'rejected' || state === 'undone') && 'text-ink-2')}>{a.summary || t('action.gone')}</p>
        </div>
        {a.documents.length > 0 && (
          <ul aria-label={t('action.documents')} className="flex max-h-72 flex-wrap items-center gap-x-4 overflow-y-auto text-sm">
            {a.documents.map((d) => (
              <li key={d.id} className="max-w-full min-w-0">
                <Link to="/documents/$documentId" params={{ documentId: d.id }} className="flex min-h-11 items-center underline decoration-line-strong/60 underline-offset-2 hover:decoration-current md:min-h-7"><span className="truncate">{d.title}</span></Link>
              </li>
            ))}
            {more > 0 && <li className="text-ink-2">{t('action.more', { count: more })}</li>}
          </ul>
        )}
        {problems.map((text) => <p key={text} className="text-sm text-ink-2">{text}</p>)}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
          {state === 'open' ? (
            <div className="mt-1 flex w-full flex-wrap gap-2 max-sm:[&>button]:flex-1">
              <Button aria-describedby={`${id}-what`} disabled={blocked} variant={name === 'remove_documents:delete' ? 'danger' : calm && !isGrave(a) ? 'secondary' : 'primary'} onClick={() => decide('confirm')}>{yes}</Button>
              <Button aria-describedby={`${id}-what`} disabled={blocked} variant="quiet" onClick={() => decide('reject')}>{t('action.no')}</Button>
            </div>
          ) : (
            <p role="status" className={cn('inline-flex min-h-9 items-center gap-1.5 text-sm font-semibold', tone)}>
              {StateIcon ? <StateIcon aria-hidden className="size-4 shrink-0" /> : <Spinner className="size-4" />}
              {t(`action.state.${state}`)}
            </p>
          )}
          {a.canUndo && !pending && <Button size="sm" variant="quiet" className="ml-auto max-md:h-11" icon={<Undo2Icon />} aria-describedby={`${id}-what`} disabled={blocked} onClick={() => decide('undo')}>{t('undo')}</Button>}
        </div>
      </div>
    </li>
  )
}

/** Why something did not happen, in whole sentences. */
function useProblems(a: ChatAction, state: Shown): string[] {
  const { t, i18n } = useTranslation('chat')
  const reason = (code: string) => t(i18n.exists(`chat:action.error.${code}`) ? `action.error.${code}` : i18n.exists(`errors:${code}`) ? `errors:${code}` : 'errors:unknown')
  if (state === 'unclear') return [t('action.unclear')]
  if (state === 'undone' && a.error) return [t('action.kept')]
  if (state !== 'failed' && state !== 'done' && state !== 'some') return []
  const out: string[] = []
  // What is done and has an error could not be undone.
  if (a.error) out.push(a.state === 'done' ? t('action.undoFailed', { reason: reason(a.error) }) : reason(a.error))
  const failed = a.failed.filter((f) => !(a.state === 'failed' && f.code === a.error && a.failed.length >= a.count))
  if (failed.length) out.push(t('action.stayed', { count: failed.length, reason: [...new Set(failed.map((f) => reason(f.code)))].join(' ') }))
  if (a.state === 'failed' && a.canUndo) out.push(t('action.partly'))
  return out
}
