import { useQueryClient } from '@tanstack/react-query'
import { CheckIcon, CopyIcon, DownloadIcon, InfoIcon, PrinterIcon, TriangleAlertIcon } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { createPortal, flushSync } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { keys as cacheKeys, type BackupStatus, type BackupTarget } from '@/api'
import { cn } from '@/lib/cn'
import { qr } from '@/lib/qr/qr'
import { Button, Field, Textarea, toast, toastError } from '@/ui'
import { refusal } from '../parts'
import { GROUPS, keyMistake } from './key'

/** Whether snapshots are stored there at all. */
export const usable = (t: BackupTarget) => t.enabled && t.test?.works === true && (t.protected || t.allowUnlocked)

export function useRefresh() {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: cacheKeys.adminBackup() })
}

/**
 * Runs a request with a secret in it or in its answer. Not a mutation, because the cache of
 * mutations keeps what was sent and what came back for some minutes. `fields` are explained by the form.
 */
export function useSecretRequest(fields: readonly string[]) {
  const refresh = useRefresh()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const run = async (work: () => Promise<void>) => {
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      await work()
    } catch (err) {
      setError(err)
      if (!fields.some((f) => refusal(err, f))) toastError(err)
      // The answer may have got lost after the server had done its part.
      void refresh()
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, run }
}

/** The heading of a step takes the focus, so that screen readers and keyboards go along. */
export function Step({ n, of, title, children }: { n?: number; of?: number; title: string; children: ReactNode }) {
  const { t } = useTranslation('backup')
  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    heading.current?.focus({ preventScroll: true })
    heading.current?.scrollIntoView?.({ block: 'nearest' })
  }, [title])
  return (
    <section className="flex flex-col gap-6">
      <div>
        {n !== undefined && of !== undefined && (
          <>
            <p className="text-sm font-semibold text-fox-text">{t('step', { n, of })}</p>
            <div aria-hidden className="mt-2 mb-4 flex gap-1.5">{Array.from({ length: of }, (_, i) => <span key={i} className={cn('h-1.5 flex-1 rounded-full', i < n ? 'bg-fox' : 'bg-press')} />)}</div>
          </>
        )}
        <h2 ref={heading} tabIndex={-1} className="scroll-mt-44 text-lg outline-none">{title}</h2>
      </div>
      {children}
    </section>
  )
}

export const Text = ({ children }: { children: ReactNode }) => <p className="max-w-[62ch] text-sm text-ink-2">{children}</p>

const points = { ok: [CheckIcon, 'text-spruce'], warn: [TriangleAlertIcon, 'text-warn'], bad: [TriangleAlertIcon, 'text-danger'], info: [InfoIcon, 'text-ink-2'] } as const

/** One sentence with a sign in front. */
export function Point({ tone, title, children }: { tone: keyof typeof points; title: ReactNode; children?: ReactNode }) {
  const { t } = useTranslation('backup')
  const [Icon, color] = points[tone]
  return (
    <li className="flex gap-3 text-sm">
      <Icon aria-hidden className={cn('mt-0.5 size-4.5 shrink-0', color)} />
      <div className="min-w-0 flex-1">
        <p className="font-semibold">{(tone === 'bad' || tone === 'warn') && <span className="sr-only">{t('attention')} </span>}{title}</p>
        {children && <div className="mt-0.5 text-ink-2">{children}</div>}
      </div>
    </li>
  )
}
export const Points = ({ children, label }: { children: ReactNode; label?: string }) => <ul aria-label={label} className="flex max-w-[62ch] flex-col gap-4">{children}</ul>

// ----- secrets on paper -----

export function QrCode({ text, label, className }: { text: string; label: string; className?: string }) {
  const rows = useMemo(() => qr(text), [text])
  const size = rows.length + 8 // with the empty border that readers need
  const path = rows.map((row, y) => row.map((on, x) => (on ? `M${x + 4} ${y + 4}h1v1h-1z` : '')).join('')).join('')
  return (
    <svg viewBox={`0 0 ${size} ${size}`} role="img" aria-label={label} shapeRendering="crispEdges" className={className}>
      <rect width={size} height={size} fill="#fff" />
      <path d={path} fill="#000" />
    </svg>
  )
}

export type Paper = {
  title: string
  /** Which one it is, such as the name of a key. */
  name: string
  secret: string
  facts: [string, string][]
  notes: string[]
  /** Name of the file, without what it is about. */
  file: string
}

const asText = (p: Paper) => [p.title, p.name, '', p.secret, '', ...p.facts.map(([k, v]) => `${k}: ${v}`), '', ...p.notes, ''].join('\r\n')

/** Shows a secret with its code, and lets people take it along. Nothing of it is stored by the page. */
export function SecretPaper({ paper: p, groups }: { paper: Paper; /** show it in groups, for people who write it down */ groups?: boolean }) {
  const { t } = useTranslation('backup')
  const [printing, setPrinting] = useState(false)
  const copy = () =>
    Promise.resolve().then(() => navigator.clipboard.writeText(p.secret)).then(() => toast({ title: t('paper.copied'), tone: 'success' }), () => toast({ title: t('paper.copyFailed'), tone: 'error' }))
  const save = () => {
    const url = URL.createObjectURL(new Blob([asText(p)], { type: 'text/plain;charset=utf-8' }))
    const a = document.createElement('a')
    a.href = url
    a.download = `${p.file}.txt`
    a.click()
    setTimeout(() => URL.revokeObjectURL(url), 10_000)
  }
  const print = () => {
    // It stays in the page until the step ends: phones go on before the paper is ready.
    flushSync(() => setPrinting(true))
    window.print()
  }
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-col items-center gap-5 rounded-md bg-card p-4 shadow-card sm:flex-row sm:items-start dark:ring-1 dark:ring-line">
        <QrCode text={p.secret} label={t('paper.code', { name: p.name })} className="w-44 shrink-0 rounded-sm" />
        <div translate="no" className="min-w-0 self-stretch sm:flex-1 sm:self-center">
          {groups ? (
            <code aria-label={p.secret} role="img" className="grid grid-cols-[repeat(auto-fill,minmax(5.25rem,1fr))] gap-x-2 gap-y-1.5 text-base">
              {p.secret.split('-').map((part, i) => (
                <span key={i} className="flex items-baseline gap-1.5"><span className="num w-4 text-right font-sans text-xs text-ink-2 select-none">{i || ''}</span>{part}</span>
              ))}
            </code>
          ) : <code className="block text-sm wrap-anywhere">{p.secret}</code>}
        </div>
      </div>
      <div className="grid gap-2 sm:grid-cols-3">
        <Button icon={<PrinterIcon />} onClick={print}>{t('paper.print')}</Button>
        <Button icon={<CopyIcon />} onClick={() => void copy()}>{t('paper.copy')}</Button>
        <Button icon={<DownloadIcon />} onClick={save}>{t('paper.save')}</Button>
      </div>
      <Text>{t('paper.traces')}</Text>
      {printing && createPortal(
        <div className="print-only">
          <h1>{p.title}</h1>
          <h2>{p.name}</h2>
          <QrCode text={p.secret} label="" className="code" />
          <p className="secret">{p.secret}</p>
          <dl>{p.facts.map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>
          {p.notes.map((n) => <p key={n}>{n}</p>)}
        </div>, document.body)}
    </div>
  )
}

/** Where somebody types a recovery key. Browsers must not look it up, correct it or remember it. */
export function KeyInput({ label, hint, value, onChange, error }: { label: string; hint?: string; value: string; onChange: (v: string) => void; error?: string }) {
  return (
    <Field label={label} hint={hint} error={error}>
      <Textarea value={value} rows={3} translate="no" autoComplete="off" autoCorrect="off" autoCapitalize="characters" spellCheck={false} data-1p-ignore data-lpignore="true"
        className="font-mono" onChange={(e) => onChange(e.target.value)} />
    </Field>
  )
}

/** What is wrong with a typed key, in words. `refused`: the server has looked at it and said no. */
export function useKeyError() {
  const { t } = useTranslation('backup')
  return (typed: string, refused?: string) => {
    const m = keyMistake(typed)
    if (!m) return refused
    return m.what === 'group' ? t('key.group', { group: m.group, of: GROUPS }) : t(`key.${m.what}`, { of: GROUPS })
  }
}

export const placeText = ({ place: p }: BackupTarget) => `${p.bucket}, ${p.region}, ${p.endpoint}`
export const firstTarget = (s: BackupStatus) => s.targets.find(usable) ?? s.targets[0]
