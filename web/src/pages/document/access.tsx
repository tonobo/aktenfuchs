import { useMutation, useQueries, useQueryClient } from '@tanstack/react-query'
import { UsersIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type DocumentDetail } from '@/api'
import { TenantLabel } from '@/components/document'
import { useMe } from '@/app/session'
import { inOrder } from '@/app/writes'
import { useFormat } from '@/lib/format'
import { Banner, Button, ConfirmDialog, Section, Switch, toast, toastError } from '@/ui'

/** Who sees the document, and whether AI services may read it. */
export function AccessSection({ doc, onShare, onGive }: { doc: DocumentDetail; onShare: () => void; onGive: () => void }) {
  const { t } = useTranslation('document')
  const { owner } = doc.access
  const targets = [...new Map(doc.access.sharedVia.map((s) => [s.targetTenantId, s.targetName])).entries()]
  // Moving, sharing and the AI rule are only for people who may edit in the owning tenant.
  const mayDecide = owner && doc.access.canEdit
  return (
    <Section title={t('access.title')}>
      <dl className="-mt-1 divide-y divide-line text-sm">
        <div className="flex min-h-11 items-center gap-3 py-2">
          <dt className="w-[38%] shrink-0 text-ink-2">{t('share.owner')}</dt>
          <dd className="min-w-0 flex-1 font-semibold"><TenantLabel tenant={{ id: doc.tenantId, name: doc.tenantName }} /></dd>
          {mayDecide && <Button size="sm" variant="quiet" className="-mr-3" onClick={onGive}>{t('access.give')}</Button>}
        </div>
        <div className="flex min-h-11 items-center gap-3 py-2">
          <dt className="w-[38%] shrink-0 text-ink-2">{t('access.sharedWith')}</dt>
          <dd className="flex min-w-0 flex-1 flex-wrap gap-x-3 gap-y-1">
            {targets.length ? targets.map(([id, name]) => <span key={id} className="inline-flex items-center gap-1.5 font-semibold text-spruce"><UsersIcon aria-hidden className="size-4" />{name}</span>) : <span className="text-ink-2">{t('access.nobody')}</span>}
          </dd>
          {mayDecide && <Button size="sm" variant="quiet" className="-mr-3" onClick={onShare}>{targets.length ? t('access.change') : t('share.action')}</Button>}
        </div>
      </dl>
      <AiSwitch doc={doc} mayDecide={mayDecide} />
    </Section>
  )
}

function AiSwitch({ doc, mayDecide }: { doc: DocumentDetail; mayDecide: boolean }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const { features } = useMe()
  const { list } = useFormat()
  const [asking, setAsking] = useState(false)
  const allowed = doc.aiPolicy === 'standard'
  const set = useMutation({
    scope: inOrder,
    mutationFn: (on: boolean) => api.documents.update(doc.id, { aiPolicy: on ? 'standard' : 'none' }),
    onSuccess: (next, on) => {
      client.setQueryData(keys.document(doc.id), next)
      toast({ title: t(on ? 'ai.isOn' : 'ai.isOff'), tone: 'success' })
    },
    onError: toastError,
    onSettled: () => {
      setAsking(false)
      void client.invalidateQueries({ queryKey: keys.documents() })
    },
  })
  // A part of a split stack or the same letter once more: what is linked may hold the same text.
  const linked = useQueries({ queries: allowed || !mayDecide || !features.ai ? [] : doc.links.filter((l) => l.kind === 'document' && l.targetId).map((l) => ({ ...queries.document(l.targetId ?? ''), retry: false })) })
    .flatMap(({ data: d }) => (d && d.access.owner && d.access.canEdit && d.aiPolicy === 'standard' && d.status !== 'trashed' ? [d] : []))
  const setLinked = useMutation({
    scope: inOrder,
    mutationFn: () => api.documents.bulk({ ids: linked.map((d) => d.id), action: 'aiPolicy', aiPolicy: 'none' }),
    onSuccess: ({ failed }) => toast(failed.length ? { title: t('domain:actions.failed', { count: failed.length }), tone: 'error' } : { title: t('ai.linkedOff'), tone: 'success' }),
    onError: toastError,
    onSettled: () => client.invalidateQueries({ queryKey: keys.documents() }),
  })
  if (!features.ai && allowed) return null
  return (
    <>
      <Switch
        checked={set.isPending ? set.variables : allowed}
        disabled={!mayDecide || set.isPending}
        // Off protects at once. On sends the content to a service, and that cannot be taken back, so it asks first.
        onCheckedChange={(on) => (on ? setAsking(true) : set.mutate(false))}
        label={t('ai.label')}
        hint={t(!allowed ? 'ai.offHint' : doc.access.owner ? 'ai.onHint' : 'ai.onInfo')}
        className="items-start"
      />
      {linked.length > 0 && (
        <Banner className="mt-3" action={<Button size="sm" busy={setLinked.isPending} onClick={() => setLinked.mutate()}>{t('ai.linkedDo')}</Button>}>
          {t('ai.linked', { titles: list(linked.map((d) => d.title)) })}
        </Banner>
      )}
      <ConfirmDialog open={asking} onOpenChange={setAsking} danger={false} title={t('ai.askTitle')} description={t('ai.askText')} confirmLabel={t('ai.allow')} busy={set.isPending} onConfirm={() => set.mutate(true)} />
    </>
  )
}
