import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, type BackupTarget } from '@/api'
import { useFormat } from '@/lib/format'
import { Banner, Button, ConfirmDialog } from '@/ui'
import { refusal, useAct } from '../parts'
import { Point, Points } from './parts'
import { CLEANUP_DAYS } from './place'

/** What the test of a target has found, in words that say what it means. */
export function Findings({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const test = x.test
  if (!test) return <Points><Point tone="info" title={t('found.untested')} /></Points>
  const s = x.settings
  return (
    <>
      <Points label={t('found.title')}>
        {!test.works ? <Point tone="bad" title={t('found.fails')}>{t('found.failsText')}</Point>
          : x.protected ? <Point tone="ok" title={t('found.protected')}>{t(x.settled ? 'found.protectedText' : 'found.unsettled')}</Point>
          : <Point tone="bad" title={t('found.open')}>{t(x.allowUnlocked ? 'found.openAllowed' : 'found.openText')}</Point>}
        {test.works && test.deletes && <Point tone="info" title={t('found.deletes')}>{t('found.deletesText')}{x.shortestLock && ` ${t('found.lockedUntil', { date: fmt.date(x.shortestLock) })}`}</Point>}
        {s?.versioning === false && <Point tone="bad" title={t('found.noVersions')} />}
        {s?.deletesVisible && <Point tone="bad" title={t('found.byAge')}>{t('found.byAgeText')}</Point>}
        {s?.cleanupDays === 0 && <Point tone="warn" title={t('found.noRule')}>{t('found.noRuleText')}<SetRule target={x} /></Point>}
        {s && s.cleanupDays !== null && s.cleanupDays > 0 && s.cleanupDays < CLEANUP_DAYS && <Point tone="warn" title={t('found.shortRule', { count: s.cleanupDays })}>{t('found.shortRuleText', { count: CLEANUP_DAYS })}</Point>}
        {s && s.cleanupDays !== null && s.cleanupDays >= CLEANUP_DAYS && <Point tone="ok" title={t('found.rule', { count: s.cleanupDays })} />}
        {s && s.cleanupDays === null && <Point tone="info" title={t('found.unknownRule')}>{t('found.unknownRuleText')}</Point>}
      </Points>
      <details className="text-sm">
        <summary className="min-h-11 cursor-pointer py-2.5 font-semibold">{t('found.details', { date: fmt.dateTime(test.at) })}</summary>
        <Points>
          {test.findings.map((f, i) => (
            <Point key={i} tone={f.ok ? 'ok' : f.what === 'extend' ? 'warn' : 'bad'} title={t(`probe.${f.what}`)}>{!f.ok && <>{t('found.failed')}{f.detail && <span lang="en" className="block wrap-anywhere">{f.detail}</span>}</>}</Point>
          ))}
        </Points>
      </details>
    </>
  )
}

function SetRule({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const set = useAct(() => api.backup.updateTarget(x.id, { cleanupDays: CLEANUP_DAYS }), { refresh: [keys.adminBackup()], done: t('found.ruleSet'), fields: ['cleanupDays'] })
  const no = refusal(set.error, 'cleanupDays')
  return (
    <div className="mt-2 flex flex-col items-start gap-2">
      <Button size="sm" busy={set.isPending} onClick={() => set.mutate()}>{t('found.setRule')}</Button>
      {no && <p role="alert" className="font-medium text-danger">{t(no === 'foreign_rules' ? 'refused.foreign_rules' : 'place.ruleDenied')}</p>}
    </div>
  )
}

/** Tries again what the bucket protects. With a message about its settings, that also means: yes, this is how I want it. */
export function TestAgain({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const [asking, setAsking] = useState(false)
  const test = useAct(() => api.backup.test(x.id), { refresh: [keys.adminBackup()], done: t('target.tested'), onDone: () => setAsking(false), fields: ['place'] })
  const accepts = x.problems.some((p) => p.check === 'settings')
  const away = refusal(test.error, 'place')
  return (
    <>
      <Button busy={test.isPending} onClick={() => (accepts ? setAsking(true) : test.mutate())}>{t('target.test')}</Button>
      {away && <p role="alert" className="w-full text-sm font-medium text-danger">{t('refused.unreachable')} {t('target.stays')}</p>}
      <ConfirmDialog open={asking} onOpenChange={setAsking} title={t('target.acceptTitle')} description={t('target.acceptText')} confirmLabel={t('target.accept')} busy={test.isPending} onConfirm={() => test.mutate()} />
    </>
  )
}

/** The ways out if a target does not protect what is stored there. */
export function Unprotected({ target: x }: { target: BackupTarget }) {
  const { t } = useTranslation('backup')
  const [asking, setAsking] = useState<'allow' | 'remove' | null>(null)
  const close = () => setAsking(null)
  const allow = useAct(() => api.backup.updateTarget(x.id, { allowUnlocked: true }), { refresh: [keys.adminBackup()], onDone: close })
  const remove = useAct(() => api.backup.removeTarget(x.id), { refresh: [keys.adminBackup()], onDone: close })
  return (
    <>
      <Banner tone="danger" title={t('open.title')}>{t(x.test?.works ? 'open.text' : 'open.failsText')}</Banner>
      <div className="flex flex-col gap-2 sm:flex-row sm:flex-wrap">
        {/* What is stored there may be all there is. */}
        {!x.snapshots && <Button variant="primary" onClick={() => setAsking('remove')}>{t('open.other')}</Button>}
        <TestAgain target={x} />
        {x.test?.works && <Button variant="quiet" onClick={() => setAsking('allow')}>{t('open.allow')}</Button>}
      </div>
      <ConfirmDialog open={asking === 'remove'} onOpenChange={close} danger={false} title={t('open.otherTitle')} description={t('open.otherText')} confirmLabel={t('open.other')} busy={remove.isPending} onConfirm={() => remove.mutate()} />
      <ConfirmDialog open={asking === 'allow'} onOpenChange={close} title={t('open.allowTitle')} description={t('open.allowText')} confirmLabel={t('open.allow')} busy={allow.isPending} onConfirm={() => allow.mutate()} />
    </>
  )
}
