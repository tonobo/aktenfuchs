import { useQuery } from '@tanstack/react-query'
import { FileKeyIcon, KeyRoundIcon, ShieldCheckIcon, Trash2Icon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type BackupTarget } from '@/api'
import { useFormat } from '@/lib/format'
import { Badge, Banner, Button, ConfirmDialog, Dialog, Field, Input, Progress, toast } from '@/ui'
import { Block, Loaded, Nothing, refusal, Row, RowButton, Rows, useAct } from '../parts'
import { Findings, TestAgain, Unprotected } from './findings'
import { AccessDialog, usePaper } from './keys'
import { placeText, Point, Points, SecretPaper, Text, usable, useRefresh } from './parts'

/** Everything about one place that snapshots go to. */
export function Target({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const refresh = useRefresh()
  const [open, setOpen] = useState<'access' | 'sheet' | 'proof' | 'remove' | null>(null)
  const close = () => setOpen(null)
  const run = useAct(() => api.backup.run(x.id), { refresh: [keys.adminBackup()] })
  const enable = useAct(() => api.backup.updateTarget(x.id, { enabled: true }), { refresh: [keys.adminBackup()] })
  const remove = useAct(() => api.backup.removeTarget(x.id), { refresh: [keys.adminBackup()], done: t('target.removed'), onDone: close })
  const busy = x.running || x.requested
  const facts: [string, string][] = [
    [t('target.last'), x.lastOkAt ? `${fmt.dateTime(x.lastOkAt)} (${fmt.ago(x.lastOkAt)})` : t('never')],
    ...(x.shortestLock ? ([[t('target.locked'), t('target.lockedText', { date: fmt.date(x.shortestLock) })]] as [string, string][]) : []),
    [t('target.size'), t('target.sizeText', { size: fmt.bytes(x.bytes), count: x.snapshots })],
    [t('target.proved'), x.provedAt ? fmt.date(x.provedAt) : t('target.notProved')],
    [t('paper.place'), placeText(x)],
  ]
  return (
    <Block title={x.name} action={!x.enabled ? <Badge>{t('off')}</Badge> : undefined}>
      {!x.enabled ? (
        <Banner tone="warn" action={<Button size="sm" busy={enable.isPending} onClick={() => enable.mutate()}>{t('target.enable')}</Button>}>{t('target.offText')}</Banner>
      ) : usable(x) ? (
        <>
          <State target={x} />
          <Button variant="primary" className="self-start max-sm:w-full" busy={run.isPending} disabled={busy} onClick={() => run.mutate()}>{t('target.run')}</Button>
        </>
      ) : <Unprotected target={x} />}
      <Problems target={x} />
      <dl className="divide-y divide-line border-y border-line text-sm">
        {facts.map(([name, value]) => (
          <div key={name} className="grid gap-x-6 gap-y-0.5 py-3 sm:grid-cols-[12rem_minmax(0,1fr)]"><dt className="font-medium text-ink-2">{name}</dt><dd className="num min-w-0 wrap-anywhere">{value}</dd></div>
        ))}
      </dl>
      <h3 className="mt-4 font-semibold">{t('found.title')}</h3>
      <Findings target={x} />
      {usable(x) && <div className="flex flex-wrap gap-2 max-sm:flex-col"><TestAgain target={x} /></div>}
      <h3 className="mt-4 font-semibold">{t('target.manage')}</h3>
      <Rows label={t('target.manage')}>
        <RowButton lead={<FileKeyIcon aria-hidden className="size-5 shrink-0 text-ink-2" />} title={t('sheet.title')} sub={t('sheet.short')} onClick={() => setOpen('sheet')} />
        <RowButton lead={<ShieldCheckIcon aria-hidden className="size-5 shrink-0 text-ink-2" />} title={t('proof.title')} sub={t('proof.short')} onClick={() => setOpen('proof')} />
        <RowButton lead={<KeyRoundIcon aria-hidden className="size-5 shrink-0 text-ink-2" />} title={t('access.title')} sub={t('access.short')} onClick={() => setOpen('access')} />
        <RowButton lead={<Trash2Icon aria-hidden className="size-5 shrink-0 text-danger" />} title={t('target.remove')} sub={t('target.removeShort')} onClick={() => setOpen('remove')} />
      </Rows>
      <Snapshots target={x} />
      {open === 'access' && <AccessDialog title={t('access.title')} text={t('access.text')} action={t('access.save')} onClose={close} onSend={async (key) => {
        await api.backup.updateTarget(x.id, key)
        await refresh()
        toast({ title: t('access.done'), tone: 'success', duration: 8000 })
        close()
      }} />}
      {open === 'sheet' && <Sheet target={x} onClose={close} />}
      {open === 'proof' && <Proof onClose={close} />}
      <ConfirmDialog open={open === 'remove'} onOpenChange={close} title={t('target.removeTitle', { name: x.name })} description={t('target.removeText')} confirmLabel={t('target.remove')} busy={remove.isPending} onConfirm={() => remove.mutate()}>
        {x.problems.length > 0 && <Banner tone="danger" className="mt-4">{t('target.removeProblems')}</Banner>}
      </ConfirmDialog>
    </Block>
  )
}

/** What happens right now, or why it does not. */
function State({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const p = x.progress
  if (x.running)
    return (
      <div className="flex flex-col gap-2 text-sm">
        <p role="status" className="font-semibold">{t('target.running')}</p>
        <Progress label={t('target.running')} value={p && p.total > 0 ? (p.done / p.total) * 100 : null} />
        {p && <p className="num text-ink-2">{t(`phase.${p.phase}`)}</p>}
      </div>
    )
  if (x.requested) return <Banner><span role="status">{t('target.requested')}</span></Banner>
  if (x.lastError)
    return (
      <Banner tone="danger" title={t('target.failed')}>
        <p>{x.nextTryAt ? t('target.failedAgain', { at: fmt.dateTime(x.nextTryAt) }) : t('target.failedText')}</p>
        <p lang="en" className="mt-1 wrap-anywhere text-ink-2">{x.lastError}</p>
      </Banner>
    )
  return null
}

function Problems({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const kinds = [...new Set(x.problems.map((p) => p.check))]
  if (!kinds.length) return null
  return (
    <Points label={t('problem.title')}>
      {kinds.map((check) => (
        <Point key={check} tone={check === 'unusual' || check === 'settings' ? 'warn' : 'bad'} title={t(`check.${check}`)}>
          {t(`check.${check}Text`)}
          {x.problems.filter((p) => p.check === check).slice(0, 5).map((p, i) => <span key={i} lang="en" className="mt-1 block wrap-anywhere">{p.detail}</span>)}
        </Point>
      ))}
    </Points>
  )
}

const FEW = 5

function Snapshots({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const [all, setAll] = useState(false)
  const list = useQuery({ ...queries.backupSnapshots(x.id), enabled: x.snapshots > 0 })
  return (
    <>
      <h3 className="mt-4 font-semibold">{t('snapshots.title')}</h3>
      {!x.snapshots ? <Nothing>{t('snapshots.none')}</Nothing> : (
        <Loaded query={list}>
          {({ items }) => (
            <>
              <Rows label={t('snapshots.title')}>
                {(all ? items : items.slice(0, FEW)).map((s) => (
                  <Row key={s.id} title={fmt.dateTime(s.createdAt)}
                    sub={[t('snapshots.documents', { count: s.documents, n: fmt.number(s.documents) }), t('snapshots.added', { size: fmt.bytes(s.addedBytes) }), s.lockedUntil && t('snapshots.locked', { date: fmt.date(s.lockedUntil) })].filter(Boolean).join(' · ')}
                    trail={(s.yearly || s.bad || s.unusual) && <>{s.yearly && <Badge>{t('snapshots.yearly')}</Badge>}{s.bad && <Badge tone="danger">{t('snapshots.bad')}</Badge>}{s.unusual && <Badge tone="warn">{t('snapshots.unusual')}</Badge>}</>} />
                ))}
              </Rows>
              {items.length > FEW && !all && <Button variant="quiet" size="sm" className="-ml-3 self-start" onClick={() => setAll(true)}>{t('snapshots.all', { count: items.length })}</Button>}
            </>
          )}
        </Loaded>
      )}
    </>
  )
}

/** The second code of the recovery sheet. It is in the state of this dialog, and gone with it. */
function Sheet({ target: x, onClose }: { target: BackupTarget; onClose: () => void }) {
  const { t } = useTranslation('backup')
  const paper = usePaper(x)
  const [text, setText] = useState('')
  if (!text)
    return <AccessDialog title={t('sheet.title')} text={t('sheet.text')} action={t('sheet.make')} onClose={onClose} onSend={async (key) => setText((await api.backup.sheet(x.id, key)).place)} />
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('sheet.title')} footer={<Button variant="primary" onClick={onClose}>{t('sheet.done')}</Button>}>
      <div className="flex flex-col gap-4">
        <Text>{t('sheet.care')}</Text>
        <SecretPaper paper={paper.place(text)} />
      </div>
    </Dialog>
  )
}

function Proof({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation('backup')
  const form = useId()
  const [code, setCode] = useState('')
  const prove = useAct(() => api.backup.prove(code.trim()), { refresh: [keys.adminBackup()], done: t('proof.done'), onDone: onClose, fields: ['code'] })
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('proof.title')} footer={<Button type="submit" form={form} variant="primary" disabled={!code.trim()} busy={prove.isPending}>{t('proof.save')}</Button>}>
      <form id={form} noValidate className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); if (code.trim() && !prove.isPending) prove.mutate() }}>
        <Text>{t('proof.text')}</Text>
        <Text>{t('proof.how')}</Text>
        <Field label={t('proof.code')} error={refusal(prove.error, 'code') && t('proof.wrong')}><Input value={code} autoComplete="off" autoCapitalize="characters" spellCheck={false} onChange={(e) => setCode(e.target.value)} /></Field>
      </form>
    </Dialog>
  )
}
