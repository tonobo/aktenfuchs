import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { BriefcaseIcon, CheckIcon, UserIcon, UsersIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type DocumentDetail, type Share, type TenantKind } from '@/api'
import { useMe, useTenants, useWritableTenants } from '@/app/session'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Banner, Button, Dialog, Segmented, Select, Skeleton } from '@/ui'
import { useGiveAway, useSharing } from './actions'
import { MoveConfirm } from './move-confirm'
import { MoveNotes } from './move-notes'
import { audienceOf, type Audience } from './values'

const MAIL = 'message/rfc822'
const icons: Record<TenantKind, typeof UserIcon> = { person: UserIcon, business: BriefcaseIcon, virtual: UsersIcon }

/** "Mara Winterfeld und Jannis Winterfeld; Greta Sommer erst nach ihrer Zusage" */
function useAudienceText() {
  const { t } = useTranslation('document')
  const { list } = useFormat()
  const { user } = useMe()
  const you = (names: string[]) => list(names.map((n) => (n === user.name ? t('share.you') : n)))
  return ({ people, pending }: Audience, kind: TenantKind) => {
    if (kind === 'person' && people.length === 1 && !pending.length) return null
    if (!people.length) return t('share.allMembers')
    return pending.length ? t('share.withPending', { people: you(people), pending: you(pending), count: pending.length }) : you(people)
  }
}

function Row({ kind, name, note, action }: { kind: TenantKind; name: ReactNode; note?: ReactNode; action?: ReactNode }) {
  const Icon = icons[kind]
  return (
    <li className="flex items-center gap-x-3 gap-y-2 py-2.5 max-sm:flex-wrap">
      <Icon aria-hidden className="size-5 shrink-0 text-ink-2" />
      <span className="min-w-0 flex-1 text-sm">
        <span className="block font-semibold">{name}</span>
        {note && <span className="block text-ink-2">{note}</span>}
      </span>
      {action}
    </li>
  )
}

/** What the other side may do with a share, changed at once. */
export function PermissionSelect({ value, name, disabled, onChange }: { value: Share['permission']; name: string; disabled?: boolean; onChange: (permission: Share['permission']) => void }) {
  const { t } = useTranslation('document')
  return (
    <Select aria-label={t('share.permissionOf', { name })} value={value} disabled={disabled} onChange={(e) => onChange(e.target.value as Share['permission'])} className="w-auto! text-sm!">
      {(['read', 'edit'] as const).map((p) => <option key={p} value={p}>{t(`domain:permission.${p}`)}</option>)}
    </Select>
  )
}

/** Who sees the document now, who would see it after sharing, and the way back. */
export function ShareDialog({ doc, open, onOpenChange }: { doc: DocumentDetail; open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('document')
  const { user } = useMe()
  const tenants = useTenants()
  const { list } = useFormat()
  const directory = useQuery({ ...queries.directory(), enabled: open })
  const shares = useQuery({ ...queries.shares(), enabled: open })
  const { share, unshare, permit, busy } = useSharing(doc)
  const audience = useAudienceText()
  const [chosen, setChosen] = useState<string | null>(null)
  const [permission, setPermission] = useState<Share['permission']>('read')

  const owner = tenants.find((x) => x.id === doc.tenantId)
  const ownerPeople = owner ? audienceOf(owner, tenants) : { people: [], pending: [] }
  const kindOf = (id: string) => directory.data?.tenants.find((x) => x.id === id)?.kind ?? tenants.find((x) => x.id === id)?.kind ?? 'person'
  const direct = new Set(doc.shares.map((s) => s.targetTenantId))
  const targets = (directory.data?.tenants ?? []).filter((x) => x.id !== doc.tenantId && !direct.has(x.id) && !(x.kind === 'person' && x.id === user.personalTenantId))
    .sort((a, b) => Number(b.kind === 'virtual') - Number(a.kind === 'virtual') || a.name.localeCompare(b.name))
  const target = targets.find((x) => x.id === chosen)
  const already = new Set([...ownerPeople.people, ...doc.access.sharedVia.flatMap((v) => audienceOf({ id: v.targetTenantId, name: v.targetName, kind: kindOf(v.targetTenantId) }, tenants).people)])
  const people = target ? audienceOf(target, tenants).people.filter((n) => n !== user.name) : []
  const added = people.filter((n) => !already.has(n))

  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title={t('share.title')}
      description={doc.title}
      footer={target && (
        <div className="flex w-full flex-wrap items-center gap-3">
          <p className="min-w-48 flex-1 text-sm" aria-live="polite">
            {permission === 'edit' && people.length ? t('share.willEdit', { names: list(people), count: people.length })
              : added.length ? t('share.willSee', { names: list(added), count: added.length })
                : audienceOf(target, tenants).people.length ? t('share.nobodyNew') : t('share.willSeeGroup', { name: target.name })}
          </p>
          <Button
            variant="primary"
            className="max-md:w-full"
            busy={busy}
            onClick={() => {
              share({ targetTenantId: target.id, targetName: target.name, permission })
              setChosen(null)
              onOpenChange(false)
            }}
          >
            {t('share.with', { name: target.name })}
          </Button>
        </div>
      )}
    >
      <h3 className="text-sm">{t('share.now')}</h3>
      <ul className="divide-y divide-line">
        <Row kind={owner?.kind ?? 'person'} name={doc.tenantName} note={[t('share.owner'), audience(ownerPeople, owner?.kind ?? 'person')].filter(Boolean).join(' · ')} />
        {doc.access.sharedVia.map((via) => {
          const kind = kindOf(via.targetTenantId)
          const own = doc.shares.find((s) => s.id === via.shareId)
          const source = own ?? shares.data?.items.find((s) => s.id === via.shareId)
          const who = audience(audienceOf({ id: via.targetTenantId, name: via.targetName, kind }, tenants), kind)
          const note = [
            who,
            source && !own && t(`domain:permission.${source.permission}`),
            source && source.subject !== 'document' && t(source.subject === 'tag' ? 'share.viaTag' : 'share.viaChannel', { name: source.subjectName }),
          ].filter(Boolean).join(' · ')
          return (
            <Row
              key={via.shareId}
              kind={kind}
              name={via.targetName}
              note={note}
              action={own ? (
                <span className="flex shrink-0 items-center gap-1 max-sm:w-full max-sm:pl-8">
                  <PermissionSelect value={own.permission} name={via.targetName} disabled={busy} onChange={(p) => permit(own, p)} />
                  <Button size="sm" variant="quiet" disabled={busy} onClick={() => unshare(own)}>{t('share.end')}</Button>
                </span>
              )
                : source && <Button size="sm" variant="quiet" asChild><Link to="/settings/$section" params={{ section: 'sharing' }}>{t('share.manage')}</Link></Button>}
            />
          )
        })}
      </ul>

      <h3 className="mt-6 mb-2 text-sm">{t('share.add')}</h3>
      {directory.isPending && <Skeleton className="h-24 rounded-md" />}
      {directory.isError && <Banner tone="danger" action={<Button size="sm" onClick={() => void directory.refetch()}>{t('retry')}</Button>}>{t('share.loadFailed')}</Banner>}
      {directory.isSuccess && targets.length === 0 && <p className="text-sm text-ink-2">{t('share.noTargets')}</p>}
      <TargetList targets={targets} value={chosen} onChange={setChosen} label={t('share.add')} note={(x) => audience(audienceOf(x, tenants), x.kind) ?? (x.managed ? t('domain:managed') : null)} />
      {target && (
        <Segmented
          className="mt-4 flex w-full"
          label={t('share.permission')}
          value={permission}
          onChange={setPermission}
          options={[{ value: 'read', label: t('domain:permission.read') }, { value: 'edit', label: t('domain:permission.edit') }]}
        />
      )}
      {target && <p className="mt-2 text-sm text-ink-2">{t(permission === 'edit' ? 'share.editMeans' : 'share.readMeans')}</p>}
      {target && doc.mime === MAIL && <Banner tone="warn" className="mt-3">{t('domain:mailShared')}</Banner>}
    </Dialog>
  )
}

type TargetItem = { id: string; name: string; kind: TenantKind; managed?: boolean }

function TargetList({ targets, value, onChange, label, note }: { targets: TargetItem[]; value: string | null; onChange: (id: string) => void; label: string; note: (t: TargetItem) => ReactNode }) {
  return (
    <div role="radiogroup" aria-label={label} className="-mx-2 flex flex-col">
      {targets.map((x) => {
        const Icon = icons[x.kind]
        const on = x.id === value
        const more = note(x)
        return (
          <label key={x.id} className={cn('flex min-h-12 cursor-pointer items-center gap-3 rounded-sm px-2 py-1.5 has-focus-visible:outline-2 has-focus-visible:outline-fox', on ? 'bg-fox-soft' : 'hover:bg-hover')}>
            <input type="radio" name={label} className="sr-only" checked={on} onChange={() => onChange(x.id)} />
            <Icon aria-hidden className="size-5 shrink-0 text-ink-2" />
            <span className="min-w-0 flex-1 text-sm">
              <span className="block font-semibold">{x.name}</span>
              {more && <span className="block text-ink-2">{more}</span>}
            </span>
            {on && <CheckIcon aria-hidden className="size-5 text-fox-text" />}
          </label>
        )
      })}
    </div>
  )
}

/** A new owner for the document: moved at once, or offered to somebody else. */
export function GiveAwayDialog({ doc, open, onOpenChange }: { doc: DocumentDetail; open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('document')
  const writable = useWritableTenants()
  const directory = useQuery({ ...queries.directory(), enabled: open })
  const handovers = useQuery({ ...queries.handovers(), enabled: open })
  const { move, offer, withdraw, busy } = useGiveAway(doc)
  const [chosen, setChosen] = useState<string | null>(null)
  const [asking, setAsking] = useState(false)
  const [withMail, setWithMail] = useState(false)
  const waiting = handovers.data?.items.find((h) => h.documentId === doc.id)
  const own: TargetItem[] = writable.filter((x) => x.id !== doc.tenantId)
  const others = (directory.data?.tenants ?? []).filter((x) => x.kind !== 'virtual' && x.id !== doc.tenantId && !own.some((o) => o.id === x.id))
  const targets = [...own, ...others]
  const target = targets.find((x) => x.id === chosen)
  const direct = own.some((x) => x.id === chosen)
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setWithMail(false)
        onOpenChange(next)
      }}
      title={t('give.title')}
      description={t('give.now', { name: doc.tenantName })}
      footer={target && !waiting && (
        <Button
          variant="primary"
          busy={busy}
          onClick={() => {
            if (direct) return setAsking(true)
            offer({ id: target.id, name: target.name, withMail })
            setChosen(null)
            onOpenChange(false)
          }}
        >
          {t(direct ? 'give.moveTo' : 'give.offerTo', { name: target.name })}
        </Button>
      )}
    >
      {waiting ? (
        <Banner action={<Button size="sm" disabled={busy} onClick={() => withdraw(waiting.id)}>{t('give.withdraw')}</Button>}>{t('give.waiting', { name: waiting.toName })}</Banner>
      ) : (
        <>
          {directory.isPending && own.length === 0 && <Skeleton className="h-24 rounded-md" />}
          <TargetList targets={targets} value={chosen} onChange={(id) => { setChosen(id); setWithMail(false) }} label={t('give.title')} note={(x) => (own.some((o) => o.id === x.id) ? null : t('give.mustAccept'))} />
          {target && (
            <p className="mt-4 text-sm text-ink-2" aria-live="polite">
              {t(direct ? 'give.moveMeans' : 'give.offerMeans', { name: target.name })}
              {doc.shares.length > 0 && ` ${t('give.sharesEnd')}`}
            </p>
          )}
          {target && !direct && <MoveNotes docs={[doc]} target={target} withMail={withMail} onWithMail={setWithMail} />}
        </>
      )}
      <MoveConfirm
        doc={doc}
        target={asking && target ? { id: target.id, name: target.name } : null}
        onClose={() => setAsking(false)}
        onMove={(to) => {
          move(to)
          setChosen(null)
          onOpenChange(false)
        }}
      />
    </Dialog>
  )
}
