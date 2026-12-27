import { useQuery } from '@tanstack/react-query'
import { KeyRoundIcon, PlusIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys as cacheKeys, queries, type BackupStatus, type BackupTarget, type NewRecoveryKey, type RecoveryKey } from '@/api'
import { useFormat } from '@/lib/format'
import { Badge, Banner, Button, ConfirmDialog, Dialog, Field, Input, toast } from '@/ui'
import { PasswordInput } from '../channels/form'
import { Block, refusal, Row, Rows, useAct } from '../parts'
import { keyMistake } from './key'
import { KeyInput, placeText, Point, Points, SecretPaper, Step, Text, useKeyError, useRefresh, useSecretRequest, type Paper } from './parts'

const MOST = 5

/** Names for new recovery keys. The answer goes to `onMade` and is kept nowhere else. */
export function NameKeys({ least, known, first, onMade, onCancel }: { least: number; known: RecoveryKey[]; /** nobody has a key yet that could open older backups */ first?: boolean; onMade: (made: NewRecoveryKey[]) => void; onCancel?: () => void }) {
  const { t } = useTranslation('backup')
  const keyError = useKeyError()
  const refresh = useRefresh()
  const { busy, error, run } = useSecretRequest(['names', 'existingKey'])
  const [names, setNames] = useState(() => (first ? [t('names.home'), t('names.friend')] : ['']))
  const [existing, setExisting] = useState('')
  const [tried, setTried] = useState(false)
  const taken = (i: number) => [...known.map((k) => k.name), ...names.filter((_, j) => j < i)].some((n) => n.trim().toLowerCase() === names[i]?.trim().toLowerCase())
  const nameError = (i: number) => (!tried ? undefined : !names[i]?.trim() ? t('names.missing') : taken(i) ? t('names.taken') : undefined)
  const submit = () => {
    setTried(true)
    if (names.some((n, i) => !n.trim() || taken(i)) || (!first && keyMistake(existing))) return
    void run(async () => {
      const { keys } = await api.backup.addKeys({ names: names.map((n) => n.trim()), ...(first ? {} : { existingKey: existing }) })
      setExisting('')
      onMade(keys) // before anything else: this is the only copy
      await refresh()
    })
  }
  const conflict = error instanceof ApiError && error.code === 'conflict'
  return (
    <form noValidate className="flex max-w-xl flex-col gap-5" onSubmit={(e) => { e.preventDefault(); submit() }}>
      {names.map((n, i) => (
        <Field key={i} label={names.length > 1 ? t('names.label', { n: i + 1 }) : t('names.one')} hint={i === 0 ? t('names.hint') : undefined} error={nameError(i)}>
          <Input value={n} maxLength={60} autoComplete="off" onChange={(e) => setNames(names.map((x, j) => (j === i ? e.target.value : x)))} />
        </Field>
      ))}
      {names.length < MOST && <Button variant="quiet" size="sm" icon={<PlusIcon />} className="-ml-3 self-start" onClick={() => setNames([...names, ''])}>{t('names.more')}</Button>}
      {names.length > least && <Button variant="quiet" size="sm" className="-mt-3 -ml-3 self-start" onClick={() => setNames(names.slice(0, -1))}>{t('names.fewer')}</Button>}
      {!first && <KeyInput label={t('names.existing')} hint={t('names.existingHint')} value={existing} onChange={setExisting} error={tried ? keyError(existing, refusal(error, 'existingKey') && t('names.existingWrong')) : undefined} />}
      {conflict && <Banner tone="warn">{t('names.conflict')}</Banner>}
      <div className="flex flex-col gap-2 sm:flex-row">
        <Button type="submit" variant="primary" busy={busy}>{t('names.make', { count: names.length })}</Button>
        {onCancel && !busy && <Button variant="quiet" onClick={onCancel}>{t('back')}</Button>}
      </div>
    </form>
  )
}

export function usePaper(target: BackupTarget | undefined) {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const version = useQuery(queries.adminStatus()).data?.version
  const facts = (more: [string, string][]): [string, string][] => [
    ...more,
    ...(target ? ([[t('paper.place'), placeText(target)], [t('paper.folder'), target.place.prefix]] as [string, string][]) : []),
    ...(version ? ([[t('paper.version'), version]] as [string, string][]) : []),
    [t('paper.date'), fmt.date(new Date().toISOString())],
  ]
  const fileName = (what: string, name: string) => `aktenfuchs-${what}-${name}`.toLowerCase().normalize('NFKD').replace(/[\u0300-\u036f]/g, '').replace(/[^a-z0-9]+/g, '-').replace(/-+$/, '')
  return {
    key: (k: NewRecoveryKey): Paper => ({
      title: t('paper.keyTitle'), name: k.name, secret: k.text ?? '', facts: facts([[t('paper.id'), k.id]]),
      notes: [t('paper.keyNote'), t('paper.useNote'), t('paper.careNote')], file: fileName(t('paper.keyFile'), k.name),
    }),
    place: (text: string): Paper => ({
      title: t('paper.placeTitle'), name: target?.name ?? '', secret: text, facts: facts([]), notes: [t('paper.placeNote'), t('paper.useNote'), t('paper.placeCare')], file: fileName(t('paper.placeFile'), target?.name ?? ''),
    }),
  }
}

/**
 * Shows each new key once and lets somebody type it in again. The texts live only in `made`, in the
 * state of the page: `onKept` tells it to forget one, and `onDone` comes after the last.
 */
export function KeepKeys({ made, target, first, step, onKept, onDone }: { made: NewRecoveryKey[]; target?: BackupTarget; /** the setup, after which the first backup starts */ first: boolean; step?: { n: number; of: number }; onKept: (id: string) => void; onDone: () => Promise<void> }) {
  const { t } = useTranslation('backup')
  const paper = usePaper(target)
  const at = made.findIndex((k) => k.text)
  const k = made[at]
  const [hidden, setHidden] = useState('') // the key that is to be typed in now
  const last = made.filter((x) => x.text).length === 1
  if (!k) return null
  const count = t('keep.count', { n: at + 1, of: made.length })
  if (hidden === k.id)
    return (
      <Step key={`${k.id}-check`} {...step} title={t('keep.checkTitle', { name: k.name })}>
        <Text>{t('keep.checkText')}</Text>
        <ConfirmForm id={k.id} busyLabel={last && first ? t('keep.finishing') : ''} onBack={() => setHidden('')} label={t('keep.check')}
          onDone={async () => {
            if (last) await onDone()
            onKept(k.id)
            toast({ title: t('keep.confirmed', { name: k.name }), tone: 'success' })
          }} />
      </Step>
    )
  return (
    <Step key={k.id} {...step} title={t('keep.title', { name: k.name })}>
      {made.length > 1 && <p className="-mt-4 text-sm font-semibold text-ink-2">{count}</p>}
      <Banner tone="warn" title={t('keep.once')}>{t('keep.onceText')}</Banner>
      <SecretPaper key={k.id} paper={paper.key(k)} groups />
      <Points label={t('where.title')}>
        <Point tone="info" title={t('where.places')}>{t('where.placesText')}</Point>
        <Point tone="warn" title={t('where.manager')}>{t('where.managerText')}</Point>
      </Points>
      <div className="flex flex-col gap-2 sm:flex-row"><Button variant="primary" onClick={() => setHidden(k.id)}>{t('keep.kept')}</Button></div>
    </Step>
  )
}

function ConfirmForm({ id, label, busyLabel, onDone, onBack }: { id: string; label: string; busyLabel?: string; onDone: () => Promise<void>; onBack?: () => void }) {
  const { t } = useTranslation('backup')
  const keyError = useKeyError()
  const { busy, error, run } = useSecretRequest(['key'])
  const [typed, setTyped] = useState('')
  // A sentence about what was sent does not stay while somebody corrects it.
  const [sent, setSent] = useState<string | null>(null)
  const shown = sent === typed ? keyError(typed, refusal(error, 'key') && t('key.other')) : undefined
  const submit = () => {
    setSent(typed)
    if (keyMistake(typed)) return
    void run(async () => {
      await api.backup.confirmKey(id, typed)
      await onDone()
    })
  }
  return (
    <form noValidate className="flex max-w-xl flex-col gap-5" onSubmit={(e) => { e.preventDefault(); submit() }}>
      <KeyInput label={t('keep.type')} hint={t('keep.typeHint')} value={typed} onChange={setTyped} error={shown} />
      <div className="flex flex-col gap-2 sm:flex-row">
        <Button type="submit" variant="primary" busy={busy}>{label}</Button>
        {onBack && !busy && <Button variant="quiet" onClick={onBack}>{t('keep.again')}</Button>}
      </div>
      <p role="status" className="sr-only">{busy ? busyLabel : ''}</p>
    </form>
  )
}

/** For a key that was shown before and never typed in. */
function ConfirmLater({ k, onClose, onDone }: { k: RecoveryKey; onClose: () => void; onDone: () => Promise<void> }) {
  const { t } = useTranslation('backup')
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('keep.checkTitle', { name: k.name })} description={t('keep.laterText')}>
      <ConfirmForm id={k.id} label={t('keep.check')} onDone={async () => {
        await onDone()
        toast({ title: t('keep.confirmed', { name: k.name }), tone: 'success' })
        onClose()
      }} />
    </Dialog>
  )
}

/** The setup was left after the keys were made. The server cannot show them again. */
export function Unfinished({ status: s, onDone }: { status: BackupStatus; onDone: () => Promise<void> }) {
  const { t } = useTranslation('backup')
  const [typing, setTyping] = useState<RecoveryKey | null>(null)
  const [asking, setAsking] = useState(false)
  const refresh = useRefresh()
  const over = useAct(() => api.backup.startOver(), { refresh: [cacheKeys.adminBackup()], onDone: () => setAsking(false) })
  const open = s.keys.filter((k) => !k.confirmedAt)
  return (
    <>
      <Banner tone="warn" title={t('unfinished.title')}>{t('unfinished.text')}</Banner>
      <KeyRows keys={s.keys} onConfirm={setTyping} />
      <Points>
        <Point tone="info" title={t('unfinished.have')}>{t('unfinished.haveText')}</Point>
        <Point tone="info" title={t('unfinished.lost')}>{t('unfinished.lostText')}</Point>
      </Points>
      <div className="flex flex-col gap-2 sm:flex-row"><Button onClick={() => setAsking(true)}>{t('unfinished.over')}</Button></div>
      {typing && <ConfirmLater k={typing} onClose={() => setTyping(null)} onDone={() => (s.keys.length - open.length >= 1 ? onDone() : refresh())} />}
      <ConfirmDialog open={asking} onOpenChange={setAsking} title={t('unfinished.overTitle')} description={t('unfinished.overText')} confirmLabel={t('unfinished.over')} busy={over.isPending} onConfirm={() => over.mutate()} />
    </>
  )
}

function KeyRows({ keys, onConfirm, onRemove }: { keys: RecoveryKey[]; onConfirm: (k: RecoveryKey) => void; onRemove?: (k: RecoveryKey) => void }) {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  return (
    <Rows label={t('keys.title')}>
      {keys.map((k) => (
        <Row key={k.id} lead={<KeyRoundIcon aria-hidden className="size-5 shrink-0 text-ink-2" />} title={k.name}
          sub={k.confirmedAt ? t('keys.confirmed', { date: fmt.date(k.confirmedAt) }) : <Badge tone="warn">{t('keys.open')}</Badge>}
          trail={(!k.confirmedAt || onRemove) && (
            <>
              {!k.confirmedAt && <Button size="sm" aria-label={t('keys.confirmOne', { name: k.name })} onClick={() => onConfirm(k)}>{t('keys.confirm')}</Button>}
              {onRemove && <Button size="sm" variant="quiet" aria-label={t('keys.removeOne', { name: k.name })} onClick={() => onRemove(k)}>{t('keys.remove')}</Button>}
            </>
          )} />
      ))}
    </Rows>
  )
}

export function KeyList({ status: s, onAdd }: { status: BackupStatus; onAdd: () => void }) {
  const { t } = useTranslation('backup')
  const refresh = useRefresh()
  const [typing, setTyping] = useState<RecoveryKey | null>(null)
  const [removing, setRemoving] = useState<RecoveryKey | null>(null)
  const remove = useAct((k: RecoveryKey) => api.backup.removeKey(k.id), { refresh: [cacheKeys.adminBackup()], done: (k) => t('keys.removed', { name: k.name }), onDone: () => setRemoving(null), conflict: t('keys.tooFew') })
  const enough = (k: RecoveryKey) => s.keys.filter((x) => x.confirmedAt && x.id !== k.id).length >= 2
  return (
    <Block title={t('keys.title')} description={t('keys.text')}>
      <KeyRows keys={s.keys} onConfirm={setTyping} onRemove={(k) => (enough(k) ? setRemoving(k) : toast({ title: t('keys.tooFew'), tone: 'error', duration: 8000 }))} />
      <Button icon={<PlusIcon />} className="self-start max-sm:w-full" onClick={onAdd}>{t('keys.add')}</Button>
      {typing && <ConfirmLater k={typing} onClose={() => setTyping(null)} onDone={refresh} />}
      <ConfirmDialog open={removing !== null} onOpenChange={() => setRemoving(null)} title={t('keys.removeTitle', { name: removing?.name ?? '' })} description={t('keys.removeText')} confirmLabel={t('keys.remove')} busy={remove.isPending} onConfirm={() => removing && remove.mutate(removing)} />
    </Block>
  )
}

/** Asks for an access key and gives it to `send`. It is forgotten when the dialog closes. */
export function AccessDialog({ title, text, action, onSend, onClose }: { title: string; text: string; action: string; onSend: (key: { accessKeyId: string; secretAccessKey: string }) => Promise<void>; onClose: () => void }) {
  const { t } = useTranslation('backup')
  const form = useId()
  const { busy, error, run } = useSecretRequest(['accessKeyId', 'secretAccessKey'])
  const [id, setId] = useState('')
  const [secret, setSecret] = useState('')
  const [tried, setTried] = useState(false)
  const no = refusal(error, 'accessKeyId') ?? refusal(error, 'secretAccessKey')
  const missing = (v: string) => (tried && !v.trim() ? t('place.missing') : undefined)
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()} title={title} description={text} footer={<Button type="submit" form={form} variant="primary" busy={busy}>{action}</Button>}>
      <form id={form} noValidate className="flex flex-col gap-5" onSubmit={(e) => {
        e.preventDefault()
        setTried(true)
        if (id.trim() && secret.trim()) void run(() => onSend({ accessKeyId: id.trim(), secretAccessKey: secret.trim() }))
      }}>
        <Field label={t('place.accessKeyId')} error={missing(id) ?? (no && t([`refused.${no}`, 'refused.invalid']))}><Input value={id} autoComplete="off" autoCapitalize="none" spellCheck={false} onChange={(e) => setId(e.target.value)} /></Field>
        <Field label={t('place.secretAccessKey')} error={missing(secret)}><PasswordInput value={secret} onChange={(e) => setSecret(e.target.value)} /></Field>
      </form>
    </Dialog>
  )
}
