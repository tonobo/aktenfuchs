import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { ArrowRightIcon, LogOutIcon, PlusIcon, Trash2Icon, UserPlusIcon, XIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys, queries, type Handover, type Member, type Role, type Tenant, type TenantKind } from '@/api'
import { useMe } from '@/app/session'
import { useUnsaved } from '@/app/unsaved'
import { TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Badge, Banner, Button, Combobox, ConfirmDialog, Dialog, Field, IconButton, Input, Section, Select, Switch } from '@/ui'
import { accessRows, type AccessRow } from './access'
import { Area, canManage, Choices, ColorPicker, COLORS, ColorTab, Loaded, Nothing, Row, RowLink, Rows, useAct } from './parts'

const refreshPeople = [keys.tenants(), keys.me(), keys.directory(), keys.shares()]

export function PeopleArea({ itemId }: { itemId?: string }) {
  return itemId ? <TenantDetail id={itemId} /> : <PeopleOverview />
}

// ----- overview -----

function PeopleOverview() {
  const { t } = useTranslation('settings')
  const { user, invitations } = useMe()
  const tenants = useQuery(queries.tenants())
  const [creating, setCreating] = useState(false)
  return (
    <Area
      title={t('area.people.title')}
      description={t('area.people.text')}
      action={<Button variant="primary" icon={<PlusIcon />} onClick={() => setCreating(true)}>{t('people.add')}</Button>}
    >
      {invitations.length > 0 && <Invitations items={invitations} />}
      <Handovers />
      <Loaded query={tenants} rows={5}>
        {({ items }) => {
          const own = items.find((x) => x.id === user.personalTenantId)
          const others = items.filter((x) => x !== own && x.kind !== 'virtual')
          const groups = items.filter((x) => x.kind === 'virtual')
          return (
            <>
              <Section title={t('people.owners')} description={t('people.ownersText')}>
                <Rows>
                  {own && <TenantRow tenant={own} note={t('people.you')} />}
                  {others.map((x) => <TenantRow key={x.id} tenant={x} note={t(`tenantKind.${x.kind}`)} />)}
                </Rows>
              </Section>
              <Section title={t('people.groups')} description={t('people.groupsText')}>
                {groups.length ? <Rows>{groups.map((x) => <TenantRow key={x.id} tenant={x} note={t('tenantKind.virtual')} />)}</Rows> : <Nothing>{t('people.noGroups')}</Nothing>}
              </Section>
              <WhoSeesWhat tenants={items} />
            </>
          )
        }}
      </Loaded>
      <CreateDialog key={String(creating)} open={creating} onOpenChange={setCreating} />
    </Area>
  )
}

function TenantRow({ tenant, note }: { tenant: Tenant; note: string }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { user } = useMe()
  const others = (tenant.members ?? []).filter((m) => m.userId !== user.id && !m.pending).map((m) => m.name)
  return (
    <RowLink
      section="people"
      itemId={tenant.id}
      lead={<ColorTab color={tenant.color} />}
      title={tenant.name}
      sub={others.length ? `${note} · ${t('people.with', { names: fmt.list(others) })}` : note}
      trail={tenant.role === 'viewer' && <Badge>{t('domain:role.viewer')}</Badge>}
    />
  )
}

function Invitations({ items }: { items: Tenant[] }) {
  const { t } = useTranslation('settings')
  const answer = useAct(({ id, accept }: { id: string; name: string; accept: boolean }) => (accept ? api.invitations.accept(id) : api.invitations.decline(id)), {
    refresh: [...refreshPeople, keys.documents()],
    done: ({ accept, name }) => t(accept ? 'invite.accepted' : 'invite.declined', { name }),
  })
  return (
    <Section title={t('invite.title')} description={t('invite.text')}>
      <Rows>
        {items.map((x) => (
          <Row
            key={x.id}
            lead={<ColorTab color={x.color} />}
            title={x.name}
            sub={t(`invite.${x.kind}`)}
            trail={
              <>
                <Button variant="quiet" disabled={answer.isPending} onClick={() => answer.mutate({ id: x.id, name: x.name, accept: false })}>{t('invite.decline')}</Button>
                <Button disabled={answer.isPending} onClick={() => answer.mutate({ id: x.id, name: x.name, accept: true })}>{t('invite.accept')}</Button>
              </>
            }
          />
        ))}
      </Rows>
    </Section>
  )
}

function Handovers() {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const { data } = useQuery(queries.handovers())
  const refresh = [keys.handovers(), keys.documents(), keys.me(), keys.tips()]
  const answer = useAct(({ item, accept }: { item: Handover; accept: boolean }) => (accept ? api.handovers.accept(item.id) : api.handovers.decline(item.id)), {
    refresh,
    done: ({ item, accept }) => t(accept ? 'handover.accepted' : 'handover.declined', { title: item.title, name: item.fromName }),
  })
  const withdraw = useAct((item: Handover) => api.handovers.withdraw(item.id), { refresh, done: (item) => t('handover.withdrawn', { title: item.title }) })
  if (!data?.items.length) return null
  const incoming = (h: Handover) => tenants.some((x) => x.id === h.toTenantId && x.role !== 'viewer')
  const sorted = [...data.items].sort((a, b) => Number(incoming(b)) - Number(incoming(a)))
  return (
    <Section title={t('handover.title')} description={t('handover.text')}>
      <Rows>
        {sorted.map((h) => (
          <Row
            key={h.id}
            // The recipient cannot open the document before accepting it.
            title={incoming(h) ? h.title : <Link to="/documents/$documentId" params={{ documentId: h.documentId }} className="hover:underline">{h.title}</Link>}
            sub={<span className="flex flex-wrap items-center gap-1.5">{h.fromName}<ArrowRightIcon role="img" aria-label={t('handover.to')} className="size-3.5" />{h.toName}</span>}
            trail={
              incoming(h) ? (
                <>
                  <Button variant="quiet" disabled={answer.isPending} onClick={() => answer.mutate({ item: h, accept: false })}>{t('handover.decline')}</Button>
                  <Button disabled={answer.isPending} onClick={() => answer.mutate({ item: h, accept: true })}>{t('handover.accept')}</Button>
                </>
              ) : (
                <Button variant="quiet" disabled={withdraw.isPending} onClick={() => withdraw.mutate(h)}>{t('handover.withdraw')}</Button>
              )
            }
          />
        ))}
      </Rows>
    </Section>
  )
}

function WhoSeesWhat({ tenants }: { tenants: Tenant[] }) {
  const { t } = useTranslation('settings')
  const shares = useQuery(queries.shares())
  if (!shares.data) return null
  return (
    <Section title={t('sees.title')} description={t('sees.text')}>
      <dl className="flex flex-col divide-y divide-line border-y border-line">
        {accessRows(tenants, shares.data.items).map((r) => (
          <div key={r.tenant.id} className="grid gap-x-6 gap-y-1 py-3.5 sm:grid-cols-[12rem_minmax(0,1fr)]">
            <dt className="text-sm font-semibold"><TenantLabel tenant={r.tenant} /></dt>
            <dd className="text-sm"><AccessText row={r} /></dd>
          </div>
        ))}
      </dl>
      <p className="max-w-[60ch] text-sm text-ink-2">{t('sees.admins')}</p>
    </Section>
  )
}

function AccessText({ row }: { row: AccessRow }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { user } = useMe()
  const all = row.all.map((n) => (n === user.name ? t('sees.you') : n))
  if (row.tenant.kind === 'virtual') return <>{t('sees.group', { names: fmt.list(all) })}</>
  return (
    <ul className="flex flex-col gap-1">
      <li>{row.all.every((n) => n === user.name) && (row.all.length > 0 || row.tenant.id === user.personalTenantId) ? t('sees.onlyYou') : all.length ? t('sees.all', { names: fmt.list(all) }) : t('sees.member')}</li>
      {row.some.map((s) => {
        const parts = [
          s.documents && t('sees.documents', { count: s.documents }),
          s.tags.length && t('sees.tags', { count: s.tags.length, names: fmt.list(s.tags.map((name) => t('quoted', { name }))) }),
          s.channels.length && t('sees.channels', { count: s.channels.length, names: fmt.list(s.channels.map((name) => t('quoted', { name }))) }),
        ].filter((x): x is string => Boolean(x))
        return <li key={s.targetId} className="text-ink-2">{t('sees.some', { name: s.name, what: fmt.list(parts) })}</li>
      })}
    </ul>
  )
}

// ----- create -----

function CreateDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('settings')
  const navigate = useNavigate()
  const formId = useId()
  const [kind, setKind] = useState<TenantKind>('virtual')
  const [name, setName] = useState('')
  const [color, setColor] = useState<string>(COLORS.green)
  const [tried, setTried] = useState(false)
  const create = useAct(api.tenants.create, {
    refresh: refreshPeople,
    done: (v) => t('people.created', { name: v.name }),
    onDone: (made) => {
      onOpenChange(false)
      void navigate({ to: '/settings/$section/$itemId', params: { section: 'people', itemId: made.id } })
    },
  })
  return (
    <Dialog open={open} onOpenChange={onOpenChange} title={t('people.add')} footer={<Button type="submit" form={formId} variant="primary" busy={create.isPending}>{t('create')}</Button>}>
      <form
        id={formId}
        noValidate
        className="flex flex-col gap-6"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (name.trim() && !create.isPending) create.mutate({ kind, name: name.trim(), color })
        }}
      >
        <Choices hideLabel label={t('people.kind')} value={kind} onChange={setKind} options={(['virtual', 'person', 'business'] as const).map((value) => ({ value, title: t(`newKind.${value}`), hint: t(`newKind.${value}Hint`) }))} />
        <Field label={t('name')} error={tried && !name.trim() ? t('nameMissing') : undefined}>
          <Input value={name} maxLength={100} autoComplete="off" placeholder={t(`newKind.${kind}Example`)} onChange={(e) => setName(e.target.value)} />
        </Field>
        <ColorPicker value={color} onChange={setColor} />
      </form>
    </Dialog>
  )
}

// ----- one tenant -----

function TenantDetail({ id }: { id: string }) {
  const { t } = useTranslation('settings')
  const tenant = useQuery(queries.tenant(id))
  const { user } = useMe()
  const { list } = useFormat()
  if (!tenant.data) return <Area back="people" title={t('area.people.title')}><Loaded query={tenant}>{() => null}</Loaded></Area>
  const x = tenant.data
  const own = x.id === user.personalTenantId
  const manage = canManage(x)
  // The archive of a child was there before its login, and its parents stay in it.
  const others = (x.members ?? []).filter((m) => m.userId !== user.id && !m.pending)
  return (
    <Area back="people" title={x.name} description={t(own ? (others.length ? 'tenant.ownManagedText' : 'tenant.ownText') : `tenant.${x.kind}Text`)}>
      {manage && <TenantForm key={`${x.name}${x.color}`} tenant={x} own={own} />}
      {manage && x.kind !== 'virtual' && <AiDefault tenant={x} />}
      {own ? (
        <Section title={t('member.title')} description={others.length ? t('member.ownManaged', { names: list(others.map((m) => m.name)) }) : t('member.own')}>
          {others.length > 0 && <Rows>{others.map((m) => <Row key={m.userId} title={m.name} sub={m.email} trail={<span className="text-sm text-ink-2">{t(`domain:role.${m.role}`)}</span>} />)}</Rows>}
        </Section>
      ) : (
        <Members tenant={x} />
      )}
      {!own && <LeaveOrDelete tenant={x} />}
    </Area>
  )
}

function TenantForm({ tenant, own }: { tenant: Tenant; own: boolean }) {
  const { t } = useTranslation('settings')
  const [name, setName] = useState(tenant.name)
  const save = useAct((body: Partial<Pick<Tenant, 'name' | 'color'>>) => api.tenants.update(tenant.id, body), { refresh: [...refreshPeople, keys.documents()] })
  const changed = name.trim() !== '' && name.trim() !== tenant.name
  useUnsaved(changed)
  return (
    <div className="flex flex-col gap-6">
      {/* The name of a person's own tenant is the name in the profile. */}
      {!own && (
        <form className="flex max-w-sm flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (changed) save.mutate({ name: name.trim() }) }}>
          <Field label={t('name')}><Input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} /></Field>
          {changed && <Button type="submit" variant="primary" busy={save.isPending} className="self-start">{t('save')}</Button>}
        </form>
      )}
      <ColorPicker value={tenant.color} onChange={(color) => save.mutate({ color })} />
    </div>
  )
}

function AiDefault({ tenant }: { tenant: Tenant }) {
  const { t } = useTranslation('settings')
  const save = useAct((ai: boolean) => api.tenants.update(tenant.id, { aiPolicyDefault: ai ? 'standard' : 'none' }), { refresh: refreshPeople })
  const on = save.isPending ? save.variables : tenant.aiPolicyDefault === 'standard'
  // How many documents there AI may still read. Only of interest once it is off.
  const { data: open = 0 } = useQuery({
    queryKey: [...keys.documentLists(), 'withAi', tenant.id],
    queryFn: async ({ signal }) => {
      const [all, closed] = await Promise.all([api.documents.list({ tenant: tenant.id, limit: 1 }, signal), api.documents.list({ tenant: tenant.id, ai: 'none', limit: 1 }, signal)])
      return all.total - closed.total
    },
    enabled: !on,
  })
  const rest = useAct(() => api.tenants.update(tenant.id, { aiPolicyDefault: 'none', aiExisting: true }), { refresh: [...refreshPeople, keys.documents()], done: t('ai.existingDone') })
  return (
    <Section title={t('ai.title')}>
      <Switch label={t('ai.default')} hint={t(on ? 'ai.on' : 'ai.off')} checked={on} disabled={save.isPending} onCheckedChange={(v) => save.mutate(v)} />
      {!on && !save.isPending && open > 0 && <Banner action={<Button size="sm" busy={rest.isPending} onClick={() => rest.mutate()}>{t('ai.existingDo')}</Button>}>{t('ai.existing', { count: open })}</Banner>}
      <p className="max-w-[60ch] text-sm text-ink-2">{t('ai.exceptions')}</p>
    </Section>
  )
}

const ROLES: Role[] = ['viewer', 'editor', 'admin']

function Members({ tenant }: { tenant: Tenant }) {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const manage = canManage(tenant)
  const group = tenant.kind === 'virtual'
  const [inviting, setInviting] = useState(false)
  const members = tenant.members ?? []
  const setRole = useAct(({ m, role }: { m: Member; role: Role }) => api.tenants.updateMember(tenant.id, m.userId, { role }), { refresh: refreshPeople, conflict: t('member.lastAdmin') })
  const remove = useAct((m: Member) => api.tenants.removeMember(tenant.id, m.userId), {
    refresh: refreshPeople,
    done: (m) => t(m.pending ? 'member.uninvited' : 'member.removed', { name: m.name }),
    conflict: t('member.lastAdmin'),
  })
  if (!members.length && !manage) return null
  return (
    <Section
      title={t('member.title')}
      description={t(group ? 'member.group' : `member.${tenant.kind}`)}
      action={manage && <Button icon={<UserPlusIcon />} onClick={() => setInviting(true)}>{t('member.invite')}</Button>}
    >
      <Rows>
        {members.map((m) => (
          <Row
            key={m.userId}
            title={m.userId === user.id ? t('member.you', { name: m.name }) : m.name}
            sub={m.email}
            trail={
              <>
                {m.pending && <Badge tone="warn">{t('member.pending')}</Badge>}
                {manage && m.userId !== user.id && !m.pending ? (
                  <Select aria-label={t('member.role', { name: m.name })} value={m.role} disabled={setRole.isPending} onChange={(e) => setRole.mutate({ m, role: e.target.value as Role })} className="w-36">
                    {ROLES.filter((r) => !group || r !== 'editor').map((r) => <option key={r} value={r}>{t(group ? `groupRole.${r}` : `domain:role.${r}`)}</option>)}
                  </Select>
                ) : (
                  !m.pending && <span className="text-sm text-ink-2">{t(group ? `groupRole.${m.role}` : `domain:role.${m.role}`)}</span>
                )}
                {manage && m.userId !== user.id && <IconButton label={t('member.remove', { name: m.name })} disabled={remove.isPending} onClick={() => remove.mutate(m)}><XIcon /></IconButton>}
              </>
            }
          />
        ))}
      </Rows>
      {inviting && <InviteDialog tenant={tenant} onClose={() => setInviting(false)} />}
    </Section>
  )
}

function InviteDialog({ tenant, onClose }: { tenant: Tenant; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const directory = useQuery(queries.directory())
  const group = tenant.kind === 'virtual'
  const [userId, setUserId] = useState<string | null>(null)
  const [role, setRole] = useState<Role>(group ? 'viewer' : 'admin')
  const people = (directory.data?.users ?? []).filter((u) => !tenant.members?.some((m) => m.userId === u.id))
  const nameOf = (id: string) => people.find((p) => p.id === id)?.name ?? ''
  const add = useAct((id: string) => api.tenants.addMember(tenant.id, { userId: id, role }), {
    refresh: refreshPeople,
    done: (id, m) => t(m.pending ? 'member.invited' : 'member.added', { name: nameOf(id) }),
    onDone: onClose,
  })
  return (
    <Dialog
      open
      onOpenChange={(open) => !open && onClose()}
      title={t('member.inviteTitle', { name: tenant.name })}
      description={t(group ? 'member.inviteText' : 'member.archiveText', { name: tenant.name })}
      footer={<Button variant="primary" disabled={!userId} busy={add.isPending} onClick={() => userId && add.mutate(userId)}>{t('member.invite')}</Button>}
    >
      {directory.data && !people.length ? (
        <Banner>{t('member.nobody')}</Banner>
      ) : (
        <div className="flex min-h-56 flex-col gap-6">
          <Field label={t('member.who')}>
            <Combobox value={userId} onChange={setUserId} loading={directory.isPending} options={people.map((p) => ({ value: p.id, label: p.name }))} placeholder={t('member.search')} />
          </Field>
          <Choices label={t('member.may')} value={role} onChange={setRole} options={ROLES.filter((r) => !group || r !== 'editor').map((r) => ({ value: r, title: t(group ? `groupRole.${r}` : `domain:role.${r}`), hint: t(group ? `groupRole.${r}Hint` : `role.${r}Hint`) }))} />
        </div>
      )}
    </Dialog>
  )
}

function LeaveOrDelete({ tenant }: { tenant: Tenant }) {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const navigate = useNavigate()
  const [asking, setAsking] = useState<'leave' | 'delete' | null>(null)
  const back = () => void navigate({ to: '/settings/$section', params: { section: 'people' }, replace: true })
  const act = useAct((what: 'leave' | 'delete') => (what === 'leave' ? api.tenants.removeMember(tenant.id, user.id) : api.tenants.remove(tenant.id)), {
    refresh: [keys.me(), keys.shares(), keys.documents(), keys.directory()],
    done: (what) => t(what === 'leave' ? 'tenant.left' : 'tenant.deleted', { name: tenant.name }),
    onDone: back,
    conflict: t(asking === 'leave' ? 'member.lastAdmin' : 'tenant.notEmpty'),
  })
  const manage = canManage(tenant)
  const mayLeave = !manage || (tenant.members ?? []).some((m) => m.userId !== user.id && m.role === 'admin' && !m.pending)
  const group = tenant.kind === 'virtual'
  return (
    <div className="flex flex-wrap gap-2 border-t border-line pt-6">
      {mayLeave && <Button icon={<LogOutIcon />} onClick={() => setAsking('leave')}>{t(group ? 'tenant.leaveGroup' : 'tenant.leave')}</Button>}
      {manage && <Button variant="quiet" icon={<Trash2Icon />} className="text-danger! hover:bg-danger-soft" onClick={() => setAsking('delete')}>{t(group ? 'tenant.deleteGroup' : 'delete')}</Button>}
      <ConfirmDialog
        open={asking !== null}
        onOpenChange={(open) => !open && setAsking(null)}
        title={t(asking === 'leave' ? 'tenant.leaveTitle' : 'tenant.deleteTitle', { name: tenant.name })}
        description={t(asking === 'leave' ? (group ? 'tenant.leaveGroupText' : 'tenant.leaveText') : group ? 'tenant.deleteGroupText' : 'tenant.deleteText', { name: tenant.name })}
        confirmLabel={t(asking === 'leave' ? 'tenant.leave' : 'delete')}
        busy={act.isPending}
        onConfirm={() => asking && act.mutate(asking, { onError: (e) => e instanceof ApiError && setAsking(null) })}
      />
    </div>
  )
}
