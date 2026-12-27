import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { BellIcon, CheckIcon, ChevronRightIcon, CopyIcon, FileXIcon, RotateCcwIcon, TagIcon, XIcon } from 'lucide-react'
import { memo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, type ChatDetail, type ChatMessage, type Citation } from '@/api'
import { flashFox } from '@/app/fox'
import { useMe } from '@/app/session'
import { NoAiIcon } from '@/components/document'
import { cn } from '@/lib/cn'
import { Fox } from '@/mascot'
import { Banner, Button, Card, IconButton, Spinner, toastError } from '@/ui'
import type { Answer } from './answers'
import { isPause, Paused } from './paused'
import { plainText } from './markdown'
import { AnswerText } from './text'

export function Question({ text }: { text: string }) {
  return <p className="ml-auto max-w-[88%] rounded-lg rounded-br-xs bg-press px-4 py-2.5 whitespace-pre-wrap md:max-w-[75%]">{text}</p>
}

/** A finished answer: text, sources, what it did, and what it left out. */
export const FinishedAnswer = memo(function FinishedAnswer({ chatId, message: m, onRetry }: { chatId: string; message: ChatMessage; onRetry?: () => void }) {
  const { t } = useTranslation('chat')
  return (
    <div className="group/answer flex flex-col gap-3">
      <Steps tools={m.toolCalls} />
      {m.content && <AnswerText text={m.content} citations={m.citations} />}
      <Sources citations={m.citations} />
      {m.pendingAction && <ActionCard chatId={chatId} action={m.pendingAction} />}
      {m.excludedNoAi > 0 && (
        <p className="flex items-start gap-2 text-sm text-ink-2">
          <NoAiIcon className="mt-0.5 size-4 shrink-0" />
          <span>{t('excluded', { count: m.excludedNoAi })} <Link to="/stats" className="font-medium text-ink underline underline-offset-2">{t('excludedStats')}</Link></span>
        </p>
      )}
      {(m.error || m.stopped) && <Failure code={m.error ?? 'stopped'} onRetry={onRetry} />}
      {m.content && !m.error && <CopyButton text={m.content} />}
    </div>
  )
})

export function Failure({ code, onRetry }: { code: string; onRetry?: () => void }) {
  const { t, i18n } = useTranslation('chat')
  const retry = onRetry && <Button size="sm" icon={<RotateCcwIcon />} onClick={onRetry}>{t('again')}</Button>
  if (code === 'stopped' || code === 'unanswered') return <div className="flex flex-wrap items-center gap-3 text-sm text-ink-2"><span>{t(code)}</span>{retry}</div>
  if (isPause(code)) return <Paused code={code} action={retry} />
  const text = i18n.exists(`chat:error.${code}`) ? t(`error.${code}`) : t(i18n.exists(`errors:${code}`) ? `errors:${code}` : 'errors:unknown')
  return <Banner tone="danger" action={retry}>{text}</Banner>
}

/** The answer while it is written. Screen readers hear only that it is coming and then that it is there. */
export function LiveAnswer({ answer }: { answer: Answer }) {
  const { t } = useTranslation('chat')
  const { mascot } = useMe().user
  const last = answer.tools.at(-1)
  return (
    <div className="flex flex-col gap-3" aria-busy>
      {!answer.text && (
        <div className="flex min-h-14 items-center gap-3 text-ink-2">
          {mascot === 'off' ? <Spinner className="size-5" /> : <Fox state="search" size={56} look="ahead" className="-my-1 -ml-1 shrink-0" />}
          <span className="min-w-0 animate-shimmer">{last ? <Step tool={last} /> : t('thinking')}</span>
        </div>
      )}
      {answer.text && <Steps tools={answer.tools} />}
      {answer.text && <AnswerText text={answer.text} citations={answer.citations} streaming />}
      <Sources citations={answer.citations} />
    </div>
  )
}

function Step({ tool }: { tool: ChatMessage['toolCalls'][number] }) {
  const { t, i18n } = useTranslation('chat')
  const what = t(i18n.exists(`chat:tool.${tool.name}`) ? `tool.${tool.name}` : 'tool.other')
  return <>{what}{tool.summary && <span className="font-normal">{': '}{tool.summary}</span>}</>
}

/** What the fox looked at, folded away: most people only want the answer. */
function Steps({ tools }: { tools: ChatMessage['toolCalls'] }) {
  const { t } = useTranslation('chat')
  if (!tools.length) return null
  return (
    <details className="group/steps text-sm text-ink-2">
      <summary className="inline-flex min-h-8 list-none items-center gap-1 rounded-sm hover:text-ink [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon aria-hidden className="size-4 transition-transform duration-150 group-open/steps:rotate-90" />
        {t('steps', { count: tools.length })}
      </summary>
      <ol className="mt-1 ml-5 list-decimal space-y-1 pl-1">{tools.map((x, i) => <li key={i}><Step tool={x} /></li>)}</ol>
    </details>
  )
}

function Sources({ citations }: { citations: Citation[] }) {
  const { t } = useTranslation('chat')
  if (!citations.length) return null
  const chip = 'inline-flex min-h-11 max-w-full items-center gap-2 rounded-md border px-3 py-1.5 text-sm md:min-h-9'
  return (
    <ul aria-label={t('sources')} className="flex flex-wrap gap-2">
      {citations.map((c) => {
        const inner = (
          <>
            <span className={cn('num grid h-5 min-w-5 shrink-0 place-items-center rounded-[0.3125rem] px-1 text-xs font-bold', c.available ? 'bg-fox-soft text-fox-text' : 'bg-press')}>{c.n}</span>
            <span className={cn('truncate font-medium', !c.available && 'line-through')}>{c.title}</span>
          </>
        )
        return (
          <li key={c.n} className="max-w-full min-w-0">
            {c.available ? (
              <Link to="/documents/$documentId" params={{ documentId: c.documentId }} search={c.page ? { page: c.page } : {}} className={cn(chip, 'border-line bg-card transition-colors duration-150 hover:border-line-strong')}>
                {inner}
                {c.page && <span className="num shrink-0 text-ink-2">{t('page', { n: c.page })}</span>}
              </Link>
            ) : (
              <span title={t('sourceGone', { title: c.title })} className={cn(chip, 'border-dashed border-line-strong/60 text-ink-2')}>{inner}<FileXIcon aria-label={t('sourceGone', { title: c.title })} className="size-4 shrink-0" /></span>
            )}
          </li>
        )
      })}
    </ul>
  )
}

/** The fox changes nothing by itself: this card is the only way from a proposal to a change. */
function ActionCard({ chatId, action }: { chatId: string; action: NonNullable<ChatMessage['pendingAction']> }) {
  const { t } = useTranslation('chat')
  const client = useQueryClient()
  const decide = useMutation({
    mutationFn: (confirm: boolean) => api.chats.action(chatId, action.id, confirm),
    onSuccess: (m, confirm) => {
      client.setQueryData<ChatDetail>(keys.chat(chatId), (chat) => chat && { ...chat, messages: chat.messages.map((x) => (x.id === m.id ? m : x)) })
      if (!confirm) return
      flashFox('joy')
      for (const queryKey of [keys.documents(), keys.deadlines(), keys.tags(), keys.tips()]) void client.invalidateQueries({ queryKey })
    },
    onError: (err) => {
      toastError(err)
      void client.invalidateQueries({ queryKey: keys.chat(chatId) })
    },
  })
  const Icon = action.kind === 'create_reminder' ? BellIcon : TagIcon
  return (
    <Card className="flex max-w-xl flex-wrap items-center gap-x-4 gap-y-3 p-4">
      <Icon aria-hidden className="size-5 shrink-0 text-fox-text" />
      <div className="min-w-48 flex-1">
        <p className="text-sm text-ink-2">{t(`action.${action.kind}`)}</p>
        <p className="font-semibold">{action.summary}</p>
      </div>
      {action.state === 'open' ? (
        <div className="flex gap-2 max-sm:w-full [&>button]:max-sm:flex-1">
          <Button disabled={decide.isPending} onClick={() => decide.mutate(false)}>{t('action.no')}</Button>
          <Button variant="primary" busy={decide.isPending} onClick={() => decide.mutate(true)}>{t('action.yes')}</Button>
        </div>
      ) : (
        <p role="status" className={cn('inline-flex items-center gap-1.5 text-sm font-semibold', action.state === 'done' ? 'text-spruce' : 'text-ink-2')}>
          {action.state === 'done' ? <CheckIcon aria-hidden className="size-4" /> : <XIcon aria-hidden className="size-4" />}
          {t(`action.${action.state}`)}
        </p>
      )}
    </Card>
  )
}

function CopyButton({ text }: { text: string }) {
  const { t } = useTranslation('chat')
  const [copied, setCopied] = useState(false)
  // Missing on pages without https.
  if (!('clipboard' in navigator)) return null
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(plainText(text))
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    } catch (err) {
      toastError(err)
    }
  }
  return (
    <IconButton size="sm" label={t(copied ? 'copied' : 'copy')} onClick={() => void copy()} className="-mt-1 -ml-2 md:opacity-0 md:group-hover/answer:opacity-100 md:focus-visible:opacity-100">
      {copied ? <CheckIcon /> : <CopyIcon />}
    </IconButton>
  )
}
