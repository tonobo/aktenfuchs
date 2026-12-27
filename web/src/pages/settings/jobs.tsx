import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { CircleCheckIcon, RotateCcwIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Job } from '@/api'
import { useFormat } from '@/lib/format'
import { Button, EmptyState } from '@/ui'
import { Area, Loaded, Row, Rows, useAct } from './parts'

export function JobsArea() {
  const { t } = useTranslation('settings')
  const jobs = useQuery(queries.jobs('dead'))
  const all = useAct((items: Job[]) => Promise.all(items.map((j) => api.jobs.retry(j.id))), { refresh: [keys.jobs(), keys.documents()], done: t('job.retried') })
  const items = jobs.data?.items ?? []
  return (
    <Area
      title={t('area.jobs.title')}
      description={t('area.jobs.text')}
      action={items.length > 1 && <Button icon={<RotateCcwIcon />} busy={all.isPending} onClick={() => all.mutate(items)}>{t('job.retryAll')}</Button>}
    >
      <Loaded query={jobs}>
        {() => (items.length ? <Rows>{items.map((j) => <JobRow key={j.id} job={j} />)}</Rows> : <EmptyState art={<CircleCheckIcon />} title={t('job.none')}>{t('job.noneText')}</EmptyState>)}
      </Loaded>
    </Area>
  )
}

function JobRow({ job }: { job: Job }) {
  const { t, i18n } = useTranslation('settings')
  const fmt = useFormat()
  const doc = useQuery({ ...queries.document(job.documentId ?? ''), enabled: job.documentId !== null })
  const retry = useAct(() => api.jobs.retry(job.id), { refresh: [keys.jobs(), keys.documents()], done: t('job.retried') })
  const name = job.kind.split('.')[0]
  const kind = i18n.exists(`settings:job.kind.${name}`) ? t(`job.kind.${name}`) : t('job.kind.other')
  const known = job.error !== undefined && i18n.exists(`settings:job.error.${job.error}`)
  return (
    <Row
      title={doc.data ? <Link to="/documents/$documentId" params={{ documentId: doc.data.id }} className="hover:underline">{doc.data.title}</Link> : kind}
      sub={
        <>
          <span className="block">{`${doc.data ? `${kind} · ` : ''}${t('job.tried', { count: job.attempts, ago: fmt.ago(job.updatedAt) })}`}</span>
          <span className="block text-ink">{known ? t(`job.error.${job.error}`) : job.error ? t('problem.detail', { detail: job.error }) : null}</span>
          {job.error === 'pdf_encrypted' && <Link to="/settings/$section" params={{ section: 'passwords' }} className="mt-1 inline-block font-semibold text-fox-text hover:underline">{t('pdf.add')}</Link>}
        </>
      }
      trail={<Button size="sm" icon={<RotateCcwIcon />} busy={retry.isPending} onClick={() => retry.mutate()}>{t('job.retry')}</Button>}
    />
  )
}
