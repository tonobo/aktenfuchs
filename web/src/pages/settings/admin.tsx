import { useQuery } from '@tanstack/react-query'
import { UserPlusIcon } from 'lucide-react'
import { useId, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type AdminStatus, type AdminUser } from '@/api'
import { useMe } from '@/app/session'
import { isPast, useFormat } from '@/lib/format'
import { Badge, Banner, Button, Dialog, Field, Input, Section, Sheet, Switch } from '@/ui'
import { PasswordInput } from './channels/form'
import { AiCosts } from './ai-costs'
import { NewAccounts, WaitingAccounts } from './accounts'
import { Backup } from './backup'
import { Area, Block, Loaded, RowButton, Rows, useAct } from './parts'

const MIN_PASSWORD = 10

export function AdminArea() {
  const { t } = useTranslation('settings')
  const status = useQuery(queries.adminStatus())
  return (
    <Area title={t('area.admin.title')} description={t('area.admin.text')}>
      <WaitingAccounts />
      <Users />
      <NewAccounts />
      <AiCosts />
      <Backup />
      <Section title={t('admin.providers')} description={t('admin.providersText')}>
        <Loaded query={status} rows={2}>{(s) => <Providers status={s} />}</Loaded>
      </Section>
      <Section title={t('admin.status')}>
        <Loaded query={status}>{(s) => <Status status={s} />}</Loaded>
      </Section>
    </Area>
  )
}

function Facts({ items }: { items: [string, ReactNode][] }) {
  return (
    <dl className="divide-y divide-line border-y border-line text-sm">
      {items.map(([name, value]) => (
        <div key={name} className="grid gap-x-6 gap-y-0.5 py-3 sm:grid-cols-[12rem_minmax(0,1fr)]">
          <dt className="font-medium text-ink-2">{name}</dt>
          <dd className="num min-w-0">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

function Providers({ status: s }: { status: AdminStatus }) {
  const { t } = useTranslation('settings')
  const model = (key: string, provider: string) => (
    <>
      <span className="block font-semibold">{s.models[key] ?? t('admin.notSet')}</span>
      <span className="block text-ink-2">{provider}{s.efforts[key] && `, ${t('admin.effort', { effort: s.efforts[key] })}`}</span>
    </>
  )
  return (
    <>
      {!s.ai && <Banner tone="warn" title={t('admin.aiOff')}>{t('admin.aiOffText')}</Banner>}
      <Facts
        items={[
          [t('admin.ocr'), s.ocrProvider === 'mistral' ? model('ocr', t('admin.mistral')) : <><span className="block font-semibold">{t('admin.tesseractName')}</span><span className="block text-ink-2">{t('admin.tesseract')}</span></>],
          ...(s.ai ? ([[t('admin.extract'), model('extract', t('admin.hetzner'))], [t('admin.sort'), model('sort', t('admin.hetzner'))], [t('admin.chat'), model('chat', t('admin.hetzner'))], [t('admin.embed'), model('embed', t('admin.hetzner'))]] as [string, ReactNode][]) : []),
        ]}
      />
    </>
  )
}

function Status({ status: s }: { status: AdminStatus }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const count = (state: 'queued' | 'running' | 'dead') => s.jobs.filter((j) => j.state === state).reduce((n, j) => n + j.count, 0)
  const waiting = Math.max(0, ...s.jobs.filter((j) => j.state === 'queued').map((j) => j.oldestSeconds))
  const documents = Object.values(s.documents).reduce((n, x) => n + x, 0)
  return (
    <Facts
      items={[
        [t('admin.version'), s.version],
        [t('admin.documents'), fmt.number(documents)],
        [t('admin.storage'), t('admin.storageText', { size: fmt.bytes(s.blobBytes), count: s.blobCount, n: fmt.number(s.blobCount) })],
        [
          t('admin.queue'),
          <span key="q" className="flex flex-wrap items-center gap-2">
            {t('admin.queueText', { queued: count('queued'), running: count('running') })}
            {waiting > 300 && <Badge tone="warn">{t('admin.stuck', { count: Math.round(waiting / 60) })}</Badge>}
            {count('dead') > 0 && <Badge tone="danger">{t('admin.dead', { count: count('dead') })}</Badge>}
          </span>,
        ],
      ]}
    />
  )
}

function Users() {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const users = useQuery(queries.adminUsers())
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<string | null>(null)
  const edited = users.data?.items.find((u) => u.id === editing && !u.waitingSince)
  return (
    <Block title={t('admin.users')} description={t('admin.usersText')} action={<Button variant="primary" icon={<UserPlusIcon />} onClick={() => setAdding(true)}>{t('admin.add')}</Button>}>
      <Loaded query={users}>
        {({ items }) => (
          <Rows>
            {items.filter((u) => !u.waitingSince).map((u) => (
              <RowButton
                key={u.id}
                title={u.id === user.id ? t('member.you', { name: u.name }) : u.name}
                sub={u.email}
                trail={<span className="flex flex-wrap justify-end gap-1.5">{u.disabled && <Badge tone="warn">{t('admin.disabled')}</Badge>}{!u.disabled && u.signInBy && isPast(u.signInBy) && <Badge tone="warn">{t('accounts.signInAgain')}</Badge>}{!u.aiAllowed && <Badge>{t('accounts.noAi')}</Badge>}{u.isAdmin && <Badge>{t('admin.admin')}</Badge>}</span>}
                onClick={() => setEditing(u.id)}
              />
            ))}
          </Rows>
        )}
      </Loaded>
      {adding && <AddUser onClose={() => setAdding(false)} />}
      {edited && <EditUser user={edited} self={edited.id === user.id} onClose={() => setEditing(null)} />}
    </Block>
  )
}

function AddUser({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation('settings')
  const id = useId()
  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [isAdmin, setIsAdmin] = useState(false)
  const [tried, setTried] = useState(false)
  const errors = {
    name: !name.trim() && t('nameMissing'),
    email: !/^[^\s@]+@[^\s@]+$/.test(email.trim()) && t('config.error.email'),
    password: password !== '' && password.length < MIN_PASSWORD && t('admin.passwordShort', { count: MIN_PASSWORD }),
  }
  const create = useAct(() => api.admin.createUser({ name: name.trim(), email: email.trim(), isAdmin, ...(password ? { password } : {}) }), { refresh: [keys.adminUsers(), keys.directory()], done: t('admin.added', { name: name.trim() }), onDone: onClose, conflict: t('admin.emailTaken') })
  const show = (e: string | false) => (tried && e ? e : undefined)
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('admin.add')} description={t('admin.addText')} footer={<Button type="submit" form={id} variant="primary" busy={create.isPending}>{t('create')}</Button>}>
      <form id={id} noValidate className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); setTried(true); if (!errors.name && !errors.email && !errors.password && !create.isPending) create.mutate() }}>
        <Field label={t('name')} error={show(errors.name)}><Input value={name} maxLength={100} autoComplete="off" onChange={(e) => setName(e.target.value)} /></Field>
        <Field label={t('admin.email')} error={show(errors.email)}><Input type="email" value={email} autoComplete="off" onChange={(e) => setEmail(e.target.value)} /></Field>
        <Field label={t('optional', { label: t('admin.password') })} hint={t('admin.passwordHint')} error={show(errors.password)}><PasswordInput value={password} onChange={(e) => setPassword(e.target.value)} /></Field>
        <Switch label={t('admin.isAdmin')} hint={t('admin.isAdminHint')} checked={isAdmin} onCheckedChange={setIsAdmin} />
      </form>
    </Dialog>
  )
}

function EditUser({ user: u, self, onClose }: { user: AdminUser; self: boolean; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const [password, setPassword] = useState('')
  const [tried, setTried] = useState(false)
  const access = useQuery(queries.adminAccess())
  const aiByGroup = Boolean(access.data?.aiGroup) && u.hasOidc
  const save = useAct((body: Parameters<typeof api.admin.updateUser>[1]) => api.admin.updateUser(u.id, body), {
    refresh: [keys.adminUsers(), keys.ai()],
    done: (body, now) => (now.waitingSince ? t('accounts.nextLogin', { name: u.name }) : t(body.password ? 'admin.passwordSet' : 'saved')),
    onDone: () => setPassword(''),
  })
  const short = password.length < MIN_PASSWORD
  return (
    <Sheet open onOpenChange={(open) => !open && onClose()} title={u.name} description={u.email}>
      <div className="flex flex-col gap-6">
        {self ? (
          <Banner>{t('admin.self')}</Banner>
        ) : (
          <>
            <Switch label={t('admin.isAdmin')} hint={t('admin.isAdminHint')} checked={u.isAdmin} disabled={save.isPending} onCheckedChange={(isAdmin) => save.mutate({ isAdmin })} />
            <Switch label={t('admin.maySignIn')} hint={t('admin.maySignInHint')} checked={!u.disabled} disabled={save.isPending} onCheckedChange={(on) => save.mutate({ disabled: !on })} />
            <Switch label={t('accounts.ai')} hint={aiByGroup ? t('accounts.aiByGroup', { group: access.data?.aiGroup }) : t('accounts.aiHint')} checked={u.aiAllowed} disabled={save.isPending || aiByGroup || !access.data} onCheckedChange={(aiAllowed) => save.mutate({ aiAllowed })} />
          </>
        )}
        <form noValidate className="flex flex-col gap-3 border-t border-line pt-6" onSubmit={(e) => { e.preventDefault(); setTried(true); if (!short && !save.isPending) save.mutate({ password }) }}>
          <Field label={t(u.hasLocal ? 'admin.newPassword' : 'admin.firstPassword')} hint={u.hasOidc ? t('admin.oidcHint') : undefined} error={tried && short && password ? t('admin.passwordShort', { count: MIN_PASSWORD }) : undefined}>
            <PasswordInput value={password} onChange={(e) => setPassword(e.target.value)} />
          </Field>
          <Button type="submit" className="self-start" disabled={!password} busy={save.isPending && save.variables.password !== undefined}>{t('admin.setPassword')}</Button>
        </form>
      </div>
    </Sheet>
  )
}
