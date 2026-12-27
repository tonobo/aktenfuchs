import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type BackupReview } from '@/api'
import { useFormat } from '@/lib/format'
import { Badge, Banner, Button, ConfirmDialog } from '@/ui'
import { Loaded, Row, Rows, useAct } from '../parts'

/** After a restore: who has access again, and the end of the pause. */
export function Restored() {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const review = useQuery(queries.adminBackupReview())
  const [asking, setAsking] = useState(false)
  // Who has gone through the list knows it, and needs no banner about the same.
  const resume = useAct(() => api.admin.resumeBackup().then(() => api.me.seenRestore().catch(() => undefined)), { refresh: [keys.adminBackup(), keys.me()], done: t('restored.resumed'), onDone: () => setAsking(false) })
  return (
    <Loaded query={review}>
      {(r) => (
        <>
          <Banner tone="warn" title={t('restored.title', { date: fmt.dateTime(r.to) })}>{t('restored.text')}</Banner>
          <Access review={r} />
          <Button variant="primary" className="self-start max-sm:w-full" onClick={() => setAsking(true)}>{t('restored.resume')}</Button>
          <ConfirmDialog open={asking} onOpenChange={setAsking} title={t('restored.resumeTitle')} description={t('restored.resumeText')} confirmLabel={t('restored.resume')} busy={resume.isPending} onConfirm={() => resume.mutate()} />
        </>
      )}
    </Loaded>
  )
}

function Access({ review: r }: { review: BackupReview }) {
  const { t } = useTranslation('backup')
  return (
    <>
      <h3 className="font-semibold">{t('restored.people')}</h3>
      <Rows label={t('restored.people')}>
        {r.people.map((p) => (
          <Row key={p.email} title={p.name} sub={<span className="wrap-anywhere">{p.email}</span>}
            trail={(p.admin || p.blocked) && <>{p.admin && <Badge>{t('settings:admin.admin')}</Badge>}{p.blocked && <Badge tone="danger">{t('settings:admin.disabled')}</Badge>}</>} />
        ))}
      </Rows>
      {r.members.length > 0 && (
        <>
          <h3 className="font-semibold">{t('restored.members')}</h3>
          <Rows label={t('restored.members')}>
            {r.members.map((m, i) => <Row key={i} title={m.name} sub={t('restored.member', { archive: m.archive, role: t(`restored.role.${m.role}`) })} trail={m.pending && <Badge>{t('restored.pending')}</Badge>} />)}
          </Rows>
        </>
      )}
      {r.shares.length > 0 && (
        <>
          <h3 className="font-semibold">{t('restored.shares')}</h3>
          <Rows label={t('restored.shares')}>
            {r.shares.map((x, i) => (
              <Row key={i} title={t('restored.share', { from: x.from, to: x.to })}
                sub={[x.documents > 0 && t('restored.documents', { count: x.documents }), x.groups > 0 && t('restored.groups', { count: x.groups })].filter(Boolean).join(', ')} />
            ))}
          </Rows>
        </>
      )}
    </>
  )
}
