
import { ArrowRightLeftIcon, DownloadIcon, HourglassIcon, MailQuestionIcon, RefreshCwIcon, UsersIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError, contentUrl, type Document, type DocumentDetail, type Suggestion } from '@/api'
import { useMe, useTenants, useWritableTenants } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Banner, Button, Checkbox, Field, Input } from '@/ui'
import { useGiveAway, useReprocess, useSharing, useUnlock } from './actions'
import { MoveConfirm } from './move-confirm'
import { useMoveNotes } from './move-notes'
import { audienceOf } from './values'

/** Without readable content: nothing was recognised, and filing would hide the problem. */
const UNREADABLE = new Set(['pdf_encrypted', 'pdf_broken', 'empty', 'unsupported'])
export const isUnreadable = (doc: Pick<Document, 'processing' | 'pageCount'>) => Boolean(doc.processing?.error) && (UNREADABLE.has(doc.processing?.error ?? '') || doc.pageCount === 0)

/** Says what went wrong and offers what helps: the password, another try, or the file itself. */
export function FailureNotice({ doc }: { doc: Document }) {
  const { t, i18n } = useTranslation('document')
  const code = doc.processing?.error
  const reprocess = useReprocess(doc.id)
  if (!code) return null
  const key = i18n.exists(`document:failure.${code}`) ? code : 'unknown'
  const waits = code === 'ai_cap' || code === 'ai_not_allowed' || code === 'ai_own'
  const mayUnlock = doc.access.owner && (code === 'pdf_encrypted' || code === 'left_encrypted')
  return (
    <Banner tone={waits ? 'info' : isUnreadable(doc) ? 'danger' : 'warn'} icon={waits && <HourglassIcon aria-hidden />} title={t(`failure.${key}.title`)}>
      <p>{t(`failure.${key}.text`)}</p>
      {mayUnlock && <UnlockForm doc={doc} />}
      {!mayUnlock && !waits && (
        <div className="mt-2.5 flex flex-wrap gap-2">
          {doc.access.canEdit && code !== 'unsupported' && code !== 'empty' && !code.startsWith('left_') && (
            <Button size="sm" icon={<RefreshCwIcon />} busy={reprocess.isPending} onClick={() => reprocess.mutate()}>{t(code === 'pages_left' ? 'readAll' : 'readAgain')}</Button>
          )}
          <Button size="sm" asChild><a href={contentUrl(doc.id, doc.access.owner ? 'original' : 'file', { download: true })} download><DownloadIcon aria-hidden />{t('downloadOriginal')}</a></Button>
        </div>
      )}
    </Banner>
  )
}

/** Tries the password at once, also on everything else that waits for one. */
function UnlockForm({ doc }: { doc: Document }) {
  const { t } = useTranslation('document')
  const [password, setPassword] = useState('')
  const [remember, setRemember] = useState(true)
  const unlock = useUnlock(doc.id)
  const wrong = unlock.error instanceof ApiError && unlock.error.fields.password === 'wrong'
  return (
    <form
      className="mt-2.5 flex flex-wrap items-end gap-2"
      onSubmit={(e) => {
        e.preventDefault()
        if (password && !unlock.isPending) unlock.mutate({ password, remember })
      }}
    >
      <Field label={t(doc.processing?.error === 'left_encrypted' ? 'failure.passwordPart' : 'failure.password')} error={wrong ? t('failure.wrong') : undefined} className="min-w-40 flex-1">
        <Input
          type="password"
          autoComplete="off"
          value={password}
          onChange={(e) => {
            setPassword(e.target.value)
            unlock.reset()
          }}
        />
      </Field>
      <Button type="submit" disabled={!password} busy={unlock.isPending}>{t('failure.unlock')}</Button>
      <Checkbox className="w-full py-1" checked={remember} onCheckedChange={setRemember} label={t('failure.remember')} hint={t('failure.rememberText')} />
    </form>
  )
}

/** "Concerns Eltern as well", "actually belongs to Lotte": one tap acts, the toast takes it back. */
export function SuggestionRows({ doc }: { doc: DocumentDetail }) {
  const { t, i18n } = useTranslation('document')
  // Once a person has filed or changed it, there is nothing left to say.
  const stranger = doc.status === 'inbox' && doc.facts.find((f) => f.key === 'recipient' && f.source === 'ai')?.value
  if (!doc.access.owner || (doc.suggestions.length === 0 && !stranger)) return null
  const reason = (s: Suggestion) => (i18n.exists(`document:suggest.reason.${s.reason}`) ? t(`suggest.reason.${s.reason}`) : null)
  return (
    <ul className="flex flex-col gap-2">
      {stranger && <Row icon={<MailQuestionIcon />} text={t('suggest.stranger', { name: stranger })} note={t('suggest.strangerNote')} action={null} />}
      {doc.suggestions.map((s) => {
        const key = `${s.kind}-${s.tenantId ?? ''}`
        if (s.kind === 'auto_file_skipped') return <li key={key} className="text-sm text-ink-2">{t('suggest.notFiled', { reason: reason(s) ?? '' })}</li>
        if (!s.tenantId || !s.tenantName) return null
        const target = { id: s.tenantId, name: s.tenantName }
        return s.kind === 'share' ? <ShareSuggestion key={key} doc={doc} target={target} reason={reason(s)} /> : <OwnerSuggestion key={key} doc={doc} target={target} reason={reason(s)} />
      })}
    </ul>
  )
}

type Target = { id: string; name: string }

export function Row({ icon, text, note, action }: { icon: ReactNode; text: ReactNode; note: ReactNode; action: ReactNode }) {
  return (
    <li className="flex items-center gap-3 rounded-md bg-spruce-soft py-2 pr-2 pl-3 text-sm">
      <span className="shrink-0 text-spruce [&_svg]:size-4.5">{icon}</span>
      <span className="min-w-0 flex-1">
        <span className="block font-semibold">{text}</span>
        {note && <span className="block text-ink-2">{note}</span>}
      </span>
      {action}
    </li>
  )
}

function ShareSuggestion({ doc, target, reason }: { doc: DocumentDetail; target: Target; reason: string | null }) {
  const { t } = useTranslation('document')
  const { list } = useFormat()
  const { user } = useMe()
  const tenants = useTenants()
  const { share, busy } = useSharing(doc)
  const kind = tenants.find((x) => x.id === target.id)?.kind ?? 'person'
  const others = audienceOf({ ...target, kind }, tenants).people.filter((n) => n !== user.name)
  const who = kind === 'person' ? null : others.length ? t('suggest.seenBy', { names: list(others) }) : null
  return (
    <Row
      icon={<UsersIcon aria-hidden />}
      text={t('suggest.share', { name: target.name })}
      note={who ?? reason}
      action={<Button size="sm" busy={busy} onClick={() => share({ targetTenantId: target.id, targetName: target.name, permission: 'read' })}>{t('share.action')}</Button>}
    />
  )
}

function OwnerSuggestion({ doc, target, reason }: { doc: DocumentDetail; target: Target; reason: string | null }) {
  const { t } = useTranslation('document')
  const direct = useWritableTenants().some((x) => x.id === target.id)
  const { move, offer, busy } = useGiveAway(doc)
  // An offer can be taken back, so it asks only if something goes along that people may not think of.
  const notes = useMoveNotes([doc], target)
  const [asking, setAsking] = useState(false)
  return (
    <Row
      icon={<ArrowRightLeftIcon aria-hidden />}
      text={t('suggest.owner', { name: target.name })}
      note={direct ? reason : t('suggest.mustAccept')}
      action={
        <>
          <Button size="sm" busy={busy} onClick={() => (direct || notes ? setAsking(true) : offer(target))}>{t(direct ? 'give.move' : 'give.offer')}</Button>
          <MoveConfirm doc={doc} target={asking ? target : null} offer={!direct} onClose={() => setAsking(false)} onMove={direct ? move : offer} />
        </>
      }
    />
  )
}
