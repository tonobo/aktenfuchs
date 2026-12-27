import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { queries, type Document, type Tenant } from '@/api'
import { useTenants } from '@/app/session'
import { Checkbox } from '@/ui'

type Doc = Pick<Document, 'id' | 'mime' | 'source' | 'tenantId' | 'access'>
const isMail = (d: Doc) => d.mime === 'message/rfc822'
const cameWithMail = (d: Doc) => d.access.owner && !isMail(d) && Boolean(d.source.from || d.source.subject || d.source.messageId)

/** Whether people read the archive `to` who do not read `from`. Of the archives of others nobody knows, so yes. */
export function newReaders(from: string, to: string, tenants: readonly Tenant[]): boolean {
  const members = (id: string) => tenants.find((x) => x.id === id)?.members?.filter((m) => !m.pending).map((m) => m.userId)
  const before = members(from) ?? []
  return members(to)?.some((id) => !before.includes(id)) ?? true
}

/** What goes along to a new owner that nobody would think of. Nothing at stake: null. */
export function useMoveNotes(docs: readonly Doc[], target: { id: string } | null) {
  const tenants = useTenants()
  const strange = target ? docs.filter((d) => newReaders(d.tenantId, target.id, tenants)) : []
  const attached = strange.filter(cameWithMail).length
  const mails = strange.filter(isMail).length
  const noAi = tenants.find((x) => x.id === target?.id)?.aiPolicyDefault === 'none'
  return attached || mails || noAi ? { attached, mails, noAi } : null
}

/** The mail that a document came with stays behind unless the person says otherwise. */
export function MoveNotes({ docs, target, withMail, onWithMail }: { docs: readonly Doc[]; target: { id: string; name: string } | null; withMail: boolean; onWithMail: (on: boolean) => void }) {
  const { t } = useTranslation('domain')
  const notes = useMoveNotes(docs, target)
  // Only for one document: what was taken out of it is still in the original.
  const detail = useQuery({ ...queries.document(docs[0]?.id ?? ''), enabled: target !== null && docs.length === 1 }).data
  const cut = docs.length === 1 && detail?.history.some((h) => h.action === 'pages_changed')
  if (!target || (!notes && !cut)) return null
  const name = target.name
  return (
    <div className="mt-3 flex flex-col gap-2 text-sm text-ink-2">
      {notes && notes.attached > 0 && <Checkbox checked={withMail} onCheckedChange={onWithMail} label={t('along.mail', { count: notes.attached })} hint={t('along.mailHint', { name })} />}
      {notes && notes.mails > 0 && <p>{t('along.whole', { count: notes.mails, name })}</p>}
      {cut && <p>{t('along.original', { name })}</p>}
      {notes?.noAi && <p>{t('along.noAi', { name })}</p>}
    </div>
  )
}
