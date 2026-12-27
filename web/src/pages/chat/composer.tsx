import { ArrowUpIcon, SquareIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { onSessionEnd } from '@/app/session'
import { keepDrafts } from '@/app/unsaved'
import { cn } from '@/lib/cn'
import { useMediaQuery } from '@/lib/store'

/** Unsent text per chat, so that looking at a source does not lose it. */
const drafts = new Map<string, string>()
onSessionEnd(() => drafts.clear())
keepDrafts(() => [...drafts.values()].some((text) => text.trim() !== ''))

export function Composer({ above, id, initial, running, disabled, placeholder, onSend, onStop }: {
  above?: ReactNode
  id: string
  initial?: string
  running: boolean
  disabled?: boolean
  placeholder: string
  onSend: (text: string) => void
  onStop?: () => void
}) {
  const { t } = useTranslation('chat')
  const touch = useMediaQuery('(pointer: coarse)')
  const input = useRef<HTMLTextAreaElement>(null)
  const [text, setText] = useState(() => initial ?? drafts.get(id) ?? '')
  useEffect(() => {
    // On phones the keyboard would cover the suggestions before anybody has seen them.
    if (!touch) input.current?.focus({ preventScroll: true })
  }, [touch])
  const change = (next: string) => {
    setText(next)
    if (next) drafts.set(id, next)
    else drafts.delete(id)
  }
  const ready = text.trim() !== '' && !running && !disabled
  const send = () => {
    if (!ready) return
    onSend(text.trim())
    change('')
  }
  return (
    // The scan button of the mobile bar reaches up into this space.
    <div className="sticky bottom-[var(--bar-h)] z-20 -mx-1 mt-auto bg-sheet px-1 pt-2 pb-8 md:pb-4">
      {above && <div className="-mt-1 pb-1.5">{above}</div>}
      <form
        onSubmit={(e) => {
          e.preventDefault()
          send()
        }}
        className={cn('flex items-end gap-2 rounded-lg border border-line-strong/60 bg-card p-1.5 pl-4 shadow-card transition-colors duration-150 focus-within:border-fox focus-within:outline focus-within:outline-fox', disabled && 'opacity-60')}
      >
        <textarea
          ref={input}
          rows={1}
          value={text}
          disabled={disabled}
          aria-label={placeholder}
          placeholder={placeholder}
          maxLength={8000}
          enterKeyHint={touch ? 'enter' : 'send'}
          onChange={(e) => change(e.target.value)}
          onKeyDown={(e) => {
            // With a touch keyboard Enter is a new line, as in every messenger.
            if (e.key !== 'Enter' || e.shiftKey || e.nativeEvent.isComposing || (touch && !e.ctrlKey && !e.metaKey)) return
            e.preventDefault()
            send()
          }}
          className="field-sizing-content max-h-48 min-h-11 flex-1 resize-none bg-transparent py-2.5 text-base outline-none placeholder:text-ink-3"
        />
        {running && onStop ? (
          <button type="button" onClick={onStop} aria-label={t('stop')} title={t('stop')} className="grid size-11 shrink-0 place-items-center rounded-md bg-ink text-sheet"><SquareIcon className="size-4 fill-current" /></button>
        ) : (
          <button type="submit" disabled={!ready} aria-label={t('send')} title={t('send')} className="grid size-11 shrink-0 place-items-center rounded-md bg-fox text-on-fox transition-colors duration-150 hover:bg-fox-hover disabled:bg-press disabled:text-ink-3"><ArrowUpIcon className="size-5" strokeWidth={2.5} /></button>
        )}
      </form>
      <p className="mt-2 text-center text-xs text-ink-2 max-md:hidden">{t('check')}</p>
    </div>
  )
}
