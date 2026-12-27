import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { FileTextIcon, InboxIcon, PlusIcon, TagIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Share, type ShareInput, type Tenant } from '@/api'
import { useMe } from '@/app/session'
import { TenantLabel } from '@/components/document'
import { PermissionSelect } from '@/components/document/sharing'
import { useFormat } from '@/lib/format'
import { Banner, Button, Combobox, ConfirmDialog, Dialog, Field, Section, Segmented, Tabs, toastUndo } from '@/ui'
import { groupShares, type ShareGroup } from './access'
import { Area, canEdit, Choices, Loaded, Row, Rows, useAct } from './parts'

export const refreshShares = [keys.shares(), keys.documents()]

/** Ends a share at once; undo creates the same one again. */
export function useRevoke() {
  const { t } = useTranslation('settings')
  const again = useAct((s: ShareInput) => api.shares.create(s), { refresh: refreshShares })
  return useAct((s: Share) => api.shares.remove(s.id), {
    refresh: refreshShares,
    onDone: (_r, { subject, subjectId, targetTenantId, permission, subjectName, targetName }) =>
      toastUndo(t('share.revoked', { what: subjectName, name: targetName }), () => again.mutate({ subject, subjectId, targetTenantId, permission })),
  })
}

/** Changes what the other side may do. */
export function usePermit() {
  const { t } = useTranslation('settings')
  return useAct(({ share, permission }: { share: Share; permission: Share['permission'] }) => api.shares.update(share.id, { permission }), {
    refresh: refreshShares,
    done: ({ share, permission }) => t('share.changed', { name: share.targetName, permission: t(`domain:permission.${permission}`) }),
  })
}

/** Ends a share from the receiving side. There is no undo: only the owner can share it again. */
function LeaveButton({ share: s, group, from }: { share: Share; group: string | null; from: string }) {
  const { t } = useTranslation('settings')
  const [asking, setAsking] = useState(false)
  const leave = useAct(() => api.shares.remove(s.id), {
    refresh: refreshShares,
    done: t('share.left', { what: s.subjectName }),
    onDone: () => setAsking(false),
  })
  return (
    <>
      <Button variant="quiet" size="sm" aria-label={t('share.leaveOne', { name: s.subjectName })} onClick={() => setAsking(true)}>{t('share.leave')}</Button>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title={t('share.leaveTitle', { name: s.subjectName })}
        description={[t(s.subject === 'document' ? 'share.leaveText' : 'share.leaveAllText', { name: from }), group && t('share.leaveGroup', { name: group })].filter(Boolean).join(' ')}
        confirmLabel={t('share.leave')}
        busy={leave.isPending}
        onConfirm={() => leave.mutate()}
      />
    </>
  )
}

export function SharingArea() {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const shares = useQuery(queries.shares())
  const directory = useQuery(queries.directory())
  const [creating, setCreating] = useState(false)
  const mine = (s: Share) => tenants.some((x) => x.id === s.ownerTenantId && x.kind !== 'virtual' && x.role !== null)
  const nameOf = (id: string) => directory.data?.tenants.find((x) => x.id === id)?.name ?? t('share.someone')
  return (
    <Area
      title={t('area.sharing.title')}
      description={t('area.sharing.text')}
      action={<Button variant="primary" icon={<PlusIcon />} onClick={() => setCreating(true)}>{t('share.auto')}</Button>}
    >
      <Loaded query={shares} rows={4}>
        {({ items }) => {
          const byMe = items.filter(mine)
          const withMe = items.filter((s) => !mine(s))
          return (
            <Tabs
              label={t('area.sharing.title')}
              items={[
                { value: 'byMe', label: t('share.byMe'), count: byMe.length, content: <Groups groups={groupShares(byMe, (s) => ({ id: s.targetTenantId, name: s.targetName }))} mine empty={t('share.noneByMe')} /> },
                { value: 'withMe', label: t('share.withMe'), count: withMe.length, content: <Groups groups={groupShares(withMe, (s) => ({ id: s.ownerTenantId, name: nameOf(s.ownerTenantId) }))} empty={t('share.noneWithMe')} /> },
              ]}
            />
          )
        }}
      </Loaded>
      {creating && <AutoShareDialog onClose={() => setCreating(false)} />}
    </Area>
  )
}

const ICONS = { document: FileTextIcon, tag: TagIcon, channel: InboxIcon }

function Groups({ groups, mine, empty }: { groups: ShareGroup[]; mine?: boolean; empty: string }) {
  const { t } = useTranslation('settings')
  if (!groups.length) return <p className="py-6 text-sm text-ink-2">{empty}</p>
  return (
    <div className="flex flex-col gap-10 pt-4">
      {groups.map((g) => (
        <Section key={g.id} title={t(mine ? 'share.to' : 'share.from', { name: g.name })}>
          <Rows>{g.items.map((s) => <ShareRow key={s.id} share={s} mine={mine} from={g.name} />)}</Rows>
        </Section>
      ))}
    </div>
  )
}

function ShareRow({ share: s, mine, from }: { share: Share; mine?: boolean; from: string }) {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const fmt = useFormat()
  const revoke = useRevoke()
  const permit = usePermit()
  const Icon = ICONS[s.subject]
  const owner = tenants.find((x) => x.id === s.ownerTenantId)
  const mayRevoke = mine && owner && canEdit(owner)
  const target = tenants.find((x) => x.id === s.targetTenantId)
  const mayLeave = !mine && target && canEdit(target)
  const title =
    s.subject === 'document' ? (
      <Link to="/documents/$documentId" params={{ documentId: s.subjectId }} className="hover:underline">{s.subjectName}</Link>
    ) : (
      t(`share.subject.${s.subject}`, { name: s.subjectName })
    )
  return (
    <Row
      lead={<Icon aria-hidden className="size-5 shrink-0 self-start text-ink-2 sm:self-center" />}
      title={title}
      sub={
        <>
          <span className="block">{[s.subject !== 'document' && t('share.future'), !mayRevoke && t(`domain:permission.${s.permission}`), fmt.ago(s.createdAt)].filter(Boolean).join(' · ')}</span>
          {mine && owner && tenants.length > 1 && <TenantLabel tenant={owner} />}
        </>
      }
      trail={mayLeave ? <LeaveButton share={s} from={from} group={target.kind === 'person' ? null : target.name} /> : mayRevoke && (
        <>
          <PermissionSelect value={permit.isPending ? permit.variables.permission : s.permission} name={s.targetName} disabled={permit.isPending} onChange={(permission) => permit.mutate({ share: s, permission })} />
          <Button variant="quiet" size="sm" busy={revoke.isPending} aria-label={t('share.revokeOne', { name: s.subjectName })} onClick={() => revoke.mutate(s)}>{t('share.revoke')}</Button>
        </>
      )}
    />
  )
}

export const useShareTargets = (exceptTenantId?: string) => {
  const { t } = useTranslation('settings')
  const { data, isPending } = useQuery(queries.directory())
  // Groups first: they are the usual target.
  const rank = { virtual: 0, person: 1, business: 2 }
  const options = (data?.tenants ?? [])
    .filter((x) => x.id !== exceptTenantId)
    .sort((a, b) => rank[a.kind] - rank[b.kind] || a.name.localeCompare(b.name))
    .map((x) => ({ value: x.id, label: x.name, hint: t(`tenantKind.${x.kind}`) }))
  return { options, loading: isPending }
}

/** Shares a tag or a channel, so that new documents follow by themselves. With `fixed`, only the target is asked. */
export function AutoShareDialog({ onClose, fixed }: { onClose: () => void; fixed?: { subject: 'tag' | 'channel'; id: string; name: string; tenantId: string } }) {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const [subject, setSubject] = useState<'tag' | 'channel'>(fixed?.subject ?? 'tag')
  const [subjectId, setSubjectId] = useState<string | null>(fixed?.id ?? null)
  const [target, setTarget] = useState<string | null>(null)
  const [permission, setPermission] = useState<Share['permission']>('read')
  const tags = useQuery({ ...queries.tags(), enabled: !fixed })
  const channels = useQuery({ ...queries.channels(), enabled: !fixed })
  const own = tenants.filter((x) => x.kind !== 'virtual' && canEdit(x))
  const source: { id: string; name: string; tenantId: string }[] = (subject === 'tag' ? tags.data?.items : channels.data?.items) ?? []
  const subjects = source.flatMap((x) => {
    const owner = own.find((o: Tenant) => o.id === x.tenantId)
    return owner ? [{ value: x.id, label: x.name, hint: own.length > 1 ? owner.name : undefined }] : []
  })
  const targets = useShareTargets(fixed?.tenantId ?? source.find((x) => x.id === subjectId)?.tenantId)
  const targetName = targets.options.find((o) => o.value === target)?.label ?? ''
  const create = useAct(api.shares.create, { refresh: refreshShares, done: () => t('share.created', { name: targetName }), onDone: onClose, conflict: t('share.exists') })
  const ready = subjectId && target
  return (
    <Dialog
      open
      onOpenChange={(open) => !open && onClose()}
      title={fixed ? t('share.fixedTitle', { name: fixed.name }) : t('share.auto')}
      description={t('share.autoText')}
      footer={<Button variant="primary" disabled={!ready} busy={create.isPending} onClick={() => ready && create.mutate({ subject, subjectId, targetTenantId: target, permission })}>{t('share.start')}</Button>}
    >
      <div className="flex flex-col gap-6">
        {!fixed && (
          <>
            <Segmented label={t('share.what')} value={subject} onChange={(v) => { setSubject(v); setSubjectId(null) }} options={[{ value: 'tag', label: t('share.byTag') }, { value: 'channel', label: t('share.byChannel') }]} />
            <Field label={t(subject === 'tag' ? 'share.whichTag' : 'share.whichChannel')}>
              <Combobox key={subject} value={subjectId} onChange={setSubjectId} options={subjects} loading={(subject === 'tag' ? tags : channels).isPending} placeholder={t('search')} />
            </Field>
          </>
        )}
        <Field label={t('share.withWhom')}>
          <Combobox value={target} onChange={setTarget} {...targets} placeholder={t('share.withWhomHint')} />
        </Field>
        <Choices label={t('share.may')} value={permission} onChange={setPermission} options={(['read', 'edit'] as const).map((value) => ({ value, title: t(`domain:permission.${value}`), hint: t(`share.${value}Hint`) }))} />
        {ready && <Banner>{t('share.effect', { name: targetName })}</Banner>}
      </div>
    </Dialog>
  )
}
