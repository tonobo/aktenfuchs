import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { DatabaseBackupIcon, PlusIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, queries, type BackupStatus, type NewRecoveryKey } from '@/api'
import { useUnsaved } from '@/app/unsaved'
import { useFormat } from '@/lib/format'
import { Banner, Button, toastError } from '@/ui'
import { Area, Block, Loaded, RowLink, Rows } from '../parts'
import { Findings, Unprotected } from './findings'
import { KeepKeys, KeyList, NameKeys, Unfinished } from './keys'
import { firstTarget, Point, Points, Step, Text, usable, useRefresh } from './parts'
import { PlaceForm } from './place'
import { Restored } from './restored'
import { Target } from './target'

const STEPS = 3

/** How the backup is doing, in one line of the administration, with the way to its page. */
export function Backup() {
  const { t } = useTranslation('backup')
  const fmt = useFormat()
  const status = useQuery(queries.adminBackup())
  return (
    <Block title={t('title')} description={t('text')}>
      <Loaded query={status} rows={1}>
        {(s) => {
          const last = s.targets.map((x) => x.lastOkAt ?? '').sort().at(-1)
          const begun = s.targets.length > 0 || s.keys.length > 0
          return (
            <>
              {s.notice === 'none' && !begun ? (
                <Banner tone="warn" title={t('notice.none')} action={<Button asChild variant="primary" size="sm"><Link to="/settings/$section/$itemId" params={{ section: 'admin', itemId: 'backup' }}>{t('setUp')}</Link></Button>}>{t('notice.noneText')}</Banner>
              ) : (
                <Rows>
                  <RowLink section="admin" itemId="backup" lead={<DatabaseBackupIcon aria-hidden className="size-5 shrink-0 text-ink-2" />}
                    title={!s.ready && begun ? t('unfinished.short') : s.notice ? t(`notice.${s.notice}`) : s.targets.length ? t(last ? 'good' : 'soon') : t('unwanted')}
                    sub={last ? t('last', { ago: fmt.ago(last) }) : s.targets.length ? t('never') : t('open.page')} />
                </Rows>
              )}
            </>
          )
        }}
      </Loaded>
    </Block>
  )
}

/** The page of the backup: the setup, and afterwards everything to look after it. */
export function BackupArea() {
  const { t } = useTranslation('backup')
  const status = useQuery({ ...queries.adminBackup(), refetchInterval: (q) => (q.state.data?.targets.some((x) => x.running || x.requested) ? 3000 : false) })
  return (
    <Area title={t('title')} description={t('text')} back="admin">
      <Loaded query={status}>{(s) => <Content status={s} />}</Loaded>
    </Area>
  )
}

/**
 * Which step it is follows from what the server knows, so a reload goes on at the right place. Only
 * the texts of new keys are here and nowhere else: whoever leaves then is asked, and afterwards
 * types in what they have kept or starts over with new keys.
 */
function Content({ status: s }: { status: BackupStatus }) {
  const { t } = useTranslation('backup')
  const refresh = useRefresh()
  const [fresh, setFresh] = useState<{ keys: NewRecoveryKey[]; first: boolean } | null>(null)
  const [adding, setAdding] = useState<'target' | 'key' | null>(null)
  const [begun, setBegun] = useState(false)
  const [seen, setSeen] = useState(false)
  const [finished, setFinished] = useState(false)
  const target = firstTarget(s)
  useUnsaved(fresh !== null, { title: t('leave.title'), text: t('leave.text'), leave: t('leave.leave') })

  /** Two keys are kept: from now on there are backups. The worker may have tried before and would wait for an hour. */
  const start = async () => {
    const asked = await Promise.all(s.targets.filter(usable).map((x) => api.backup.run(x.id))).then(() => true, (err: unknown) => { toastError(err); return false })
    await refresh()
    setFinished(asked)
  }

  const done = finished && !s.notice && !s.targets.some((x) => x.lastError && !x.requested && !x.running)

  if (fresh)
    return <KeepKeys made={fresh.keys} target={target} first={fresh.first} step={fresh.first ? { n: 3, of: STEPS } : undefined} onDone={fresh.first ? start : refresh}
      onKept={(id) => setFresh((f) => {
        const keys = f?.keys.map((k) => (k.id === id ? { ...k, text: undefined } : k)) ?? []
        return f && keys.some((k) => k.text) ? { ...f, keys } : null
      })} />

  const resting = s.restored !== null && !s.restored.resumedAt
  if (resting && !target) return <Restored />

  if (!target) {
    if (!begun) return <Intro status={s} onStart={() => setBegun(true)} />
    return <Step n={1} of={STEPS} title={t('place.title')}><Text>{t('place.text')}</Text><PlaceForm onDone={() => setFinished(s.ready)} onCancel={() => setBegun(false)} /></Step>
  }
  if (!s.ready) {
    if (!usable(target)) return <Step n={2} of={STEPS} title={t('result.title')}><Findings target={target} /><Unprotected target={target} /></Step>
    if (s.keys.length) return <Step n={3} of={STEPS} title={t('unfinished.step')}><Unfinished status={s} onDone={start} /></Step>
    if (!seen)
      return (
        <Step n={2} of={STEPS} title={t('result.title')}>
          <Findings target={target} />
          <Button variant="primary" className="self-start max-sm:w-full" onClick={() => setSeen(true)}>{t('result.next')}</Button>
        </Step>
      )
    return (
      <Step n={3} of={STEPS} title={t('names.title')}>
        <Points>
          <Point tone="info" title={t('why.what')}>{t('why.whatText')}</Point>
          <Point tone="info" title={t('why.two')}>{t('why.twoText')}</Point>
          <Point tone="warn" title={t('why.lost')}>{t('why.lostText')}</Point>
        </Points>
        <NameKeys first least={2} known={[]} onMade={(keys) => setFresh({ keys, first: true })} />
      </Step>
    )
  }
  if (adding === 'target') return <Step title={t('another.title')}><Text>{t('another.text')}</Text><PlaceForm onDone={() => setAdding(null)} onCancel={() => setAdding(null)} /></Step>
  if (adding === 'key')
    return (
      <Step title={t('keys.add')}>
        <Text>{t('keys.addText')}</Text>
        <NameKeys least={1} known={s.keys} onCancel={() => setAdding(null)} onMade={(keys) => { setAdding(null); setFresh({ keys, first: false }) }} />
      </Step>
    )
  return (
    <>
      {done && <Banner tone="fox" title={t('finished.title')}>{t('finished.text')}</Banner>}
      {!done && (s.notice === 'late' || s.notice === 'problem' || s.notice === 'none') && <Banner tone="warn" title={t(`notice.${s.notice}`)}>{t(`notice.${s.notice}Text`)}</Banner>}
      {resting && <Restored />}
      {s.targets.map((x) => <Target key={x.id} target={x} />)}
      <KeyList status={s} onAdd={() => setAdding('key')} />
      <Block title={t('another.title')} description={t('another.text')}>
        <Button icon={<PlusIcon />} className="self-start max-sm:w-full" onClick={() => setAdding('target')}>{t('another.add')}</Button>
      </Block>
    </>
  )
}

function Intro({ status: s, onStart }: { status: BackupStatus; onStart: () => void }) {
  const { t } = useTranslation('backup')
  return (
    <section className="flex flex-col gap-6">
      {s.notice === 'none' && <Banner tone="warn" title={t('notice.none')}>{t(s.expected ? 'notice.goneText' : 'notice.noneText')}</Banner>}
      {!s.notice && <Text>{t('unwanted')}</Text>}
      <h2 className="text-lg">{t('intro.title')}</h2>
      <Points>
        <Point tone="info" title={t('intro.bucket')}>{t('intro.bucketText')}</Point>
        <Point tone="info" title={t('intro.access')}>{t('intro.accessText')}</Point>
        <Point tone="info" title={t('intro.places')}>{t('intro.placesText')}</Point>
      </Points>
      <Button variant="primary" size="lg" className="self-start max-sm:w-full" onClick={onStart}>{t('intro.start')}</Button>
      <Text>{t('intro.other')}</Text>
    </section>
  )
}
