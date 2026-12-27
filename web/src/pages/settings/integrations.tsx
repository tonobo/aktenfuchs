import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ChevronRightIcon, PlusIcon, Trash2Icon, XIcon } from 'lucide-react'
import { useId, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type ApiToken, type ConnectedApp, type Firefly, type Tenant, type Webhook } from '@/api'
import { useMe } from '@/app/session'
import { useUnsaved } from '@/app/unsaved'
import { TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { useTransactions, TransactionFacts } from '@/components/document/firefly'
import { CalendarFeed, CopyValue } from '@/pages/deadlines/calendar'
import { Banner, Button, ConfirmDialog, Dialog, Field, IconButton, Input, Section, Segmented, Switch } from '@/ui'
import { PasswordInput } from './channels/form'
import { Area, Block, canManage, Loaded, Nothing, OwnerSelect, refusal, Row, Rows, useAct } from './parts'

export function IntegrationsArea() {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const owners = tenants.filter((x) => x.kind !== 'virtual' && canManage(x))
  return (
    <Area title={t('area.integrations.title')} description={t('area.integrations.text')}>
      <Section title={t('calendar.title')} description={t('calendar.text')}><CalendarFeed /></Section>
      <Assistants />
      <FireflySection owners={owners} />
      <Webhooks owners={owners} />
    </Area>
  )
}

/** Integrations end with the rights of this person, so it is good to know who it is. */
function SetUpBy({ by }: { by: Webhook['createdBy'] }) {
  const { t } = useTranslation('settings')
  return by?.name ? <span className="block text-sm text-ink-2">{t('setUpBy', { name: by.name })}</span> : null
}

const isUrl = (s: string) => /^https?:\/\/[^\s/]+/i.test(s.trim())

/** Says in plain words why the server does not take an address. */
function useAddressError() {
  const { t, i18n } = useTranslation('settings')
  return (err: unknown, field: string) => {
    const reason = refusal(err, field)
    return reason && t(i18n.exists(`settings:refused.${reason}`) ? `refused.${reason}` : 'refused.invalid')
  }
}

/** Shows something that can be read only once, and says so. */
function OnceDialog({ title, text, value, label, onClose }: { title: string; text: string; value: string; label: string; onClose: () => void }) {
  const { t } = useTranslation('settings')
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={title} footer={<Button variant="primary" onClick={onClose}>{t('once.done')}</Button>}>
      <div className="flex flex-col gap-4">
        <Banner tone="warn">{text}</Banner>
        <CopyValue value={value} label={label} />
      </div>
    </Dialog>
  )
}

// ----- assistants -----

function Assistants() {
  const { t } = useTranslation('settings')
  const { features } = useMe()
  // After a restore the keys are off, and nobody would look for them in here.
  const off = useQuery({ ...queries.apiTokens(), enabled: features.connect }).data?.items.some((x) => x.off) ?? false
  const [opened, setOpened] = useState<boolean | null>(null)
  return (
    <Block title={t('connect.title')} description={t('connect.text')}>
      <div className="flex flex-col gap-1.5">
        <span className="text-sm font-semibold">{t('connect.address')}</span>
        <CopyValue value={`${window.location.origin}/mcp`} label={t('connect.address')} className="max-w-md" />
      </div>
      {features.connect ? (
        <>
          <ConnectGuide />
          <ConnectedApps />
          <details className="group" open={opened ?? off} onToggle={(e) => setOpened(e.currentTarget.open)}>
            <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2 self-start rounded-sm text-sm font-semibold text-ink-2 hover:text-ink [&::-webkit-details-marker]:hidden">
              <ChevronRightIcon aria-hidden className="size-4 transition-transform group-open:rotate-90" />{t('connect.byHand')}
            </summary>
            <div className="flex flex-col gap-4 pt-2"><Tokens /></div>
          </details>
        </>
      ) : (
        <Tokens />
      )}
    </Block>
  )
}

/** Where Claude keeps its connectors. */
const CONNECTORS = 'claude.ai/customize/connectors'

type Program = 'app' | 'code' | 'other'

function ConnectGuide() {
  const { t } = useTranslation('settings')
  const [program, setProgram] = useState<Program>('app')
  const command = `claude mcp add --transport http aktenfuchs ${window.location.origin}/mcp`
  const steps: Record<Program, ReactNode[]> = {
    app: [
      <>{t('connect.steps.open')} <a href={`https://${CONNECTORS}`} target="_blank" rel="noreferrer" className="font-semibold text-fox-text underline underline-offset-2">{CONNECTORS}</a></>,
      t('connect.steps.add'), t('connect.steps.paste'), t('connect.steps.allow'), t('connect.steps.use'),
    ],
    code: [<>{t('connect.steps.command')}<CopyValue value={command} label={t('connect.steps.command')} className="mt-1.5" /></>, t('connect.steps.mcp'), t('connect.steps.allow')],
    other: [t('connect.steps.other'), t('connect.steps.allow')],
  }
  return (
    <div className="flex max-w-[62ch] flex-col gap-3">
      <Segmented<Program> label={t('connect.program')} value={program} onChange={setProgram} className="self-start" options={(['app', 'code', 'other'] as const).map((value) => ({ value, label: t(`connect.${value}`) }))} />
      <ol className="flex list-decimal flex-col gap-2 pl-5 text-sm marker:font-semibold marker:text-ink-2">
        {steps[program].map((step, i) => <li key={i} className="pl-1">{step}</li>)}
      </ol>
      <p className="text-sm text-ink-2">{t(`connect.note.${program}`)}</p>
    </div>
  )
}

function ConnectedApps() {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { tenants } = useMe()
  const apps = useQuery(queries.connectedApps())
  const [removing, setRemoving] = useState<ConnectedApp | null>(null)
  const remove = useAct((x: ConnectedApp) => api.connectedApps.remove(x.id), { refresh: [keys.connectedApps()], done: (x) => t('connect.removed', { name: x.name }), onDone: () => setRemoving(null) })
  const only = (ids: string[]) => t('connect.limited', { names: tenants.filter((x) => ids.includes(x.id)).map((x) => x.name).join(', ') })
  return (
    <div className="flex flex-col gap-2">
      <h3 className="text-sm font-semibold">{t('connect.apps')}</h3>
      <Loaded query={apps} rows={1}>
        {({ items }) =>
          items.length ? (
            <Rows label={t('connect.apps')}>
              {items.map((x) => (
                <Row key={x.id} title={x.name} trail={<Button size="sm" aria-label={t('connect.remove', { name: x.name })} onClick={() => setRemoving(x)}>{t('connect.removeConfirm')}</Button>}
                  sub={[x.host, x.lastUsedAt ? t('token.used', { ago: fmt.ago(x.lastUsedAt) }) : t('token.unused'), x.tenants && only(x.tenants)].filter(Boolean).join(' · ')} />
              ))}
            </Rows>
          ) : (
            <Nothing>{t('connect.none')}</Nothing>
          )
        }
      </Loaded>
      <ConfirmDialog open={removing !== null} onOpenChange={(open) => !open && setRemoving(null)} title={t('connect.removeTitle', { name: removing?.name ?? '' })} description={t('connect.removeText')} confirmLabel={t('connect.removeConfirm')} busy={remove.isPending} onConfirm={() => removing && remove.mutate(removing)} />
    </div>
  )
}

/** Tokens made by hand, for programs that cannot open a browser. */
function Tokens() {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const tokens = useQuery(queries.apiTokens())
  const [adding, setAdding] = useState(false)
  const [made, setMade] = useState<ApiToken | null>(null)
  const [removing, setRemoving] = useState<ApiToken | null>(null)
  const remove = useAct((x: ApiToken) => api.apiTokens.remove(x.id), { refresh: [keys.apiTokens()], done: (x) => t('token.removed', { name: x.name }), onDone: () => setRemoving(null) })
  const enable = useAct((x: ApiToken) => api.apiTokens.enable(x.id), { refresh: [keys.apiTokens()], done: (x) => t('token.enabled', { name: x.name }) })
  return (
    <>
      <p className="max-w-[62ch] text-sm text-ink-2">{t('token.text')}</p>
      <Loaded query={tokens} rows={1}>
        {({ items }) =>
          items.length ? (
            <Rows>
              {items.map((x) => <Row key={x.id} title={x.name} sub={x.off ? <span className="text-danger">{t('token.off')}</span> : x.lastUsedAt ? t('token.used', { ago: fmt.ago(x.lastUsedAt) }) : t('token.unused')} trail={
                <>
                  {x.off && <Button size="sm" aria-label={t('token.enableOne', { name: x.name })} busy={enable.isPending && enable.variables.id === x.id} onClick={() => enable.mutate(x)}>{t('switchOn')}</Button>}
                  <IconButton label={t('token.remove', { name: x.name })} onClick={() => setRemoving(x)}><Trash2Icon /></IconButton>
                </>
              } />)}
            </Rows>
          ) : (
            <Nothing>{t('token.none')}</Nothing>
          )
        }
      </Loaded>
      <Button size="sm" className="self-start" icon={<PlusIcon />} onClick={() => setAdding(true)}>{t('token.add')}</Button>
      {adding && <TokenDialog onClose={() => setAdding(false)} onMade={(x) => { setAdding(false); setMade(x) }} />}
      {made?.token && <OnceDialog title={t('token.made', { name: made.name })} text={t('token.once')} value={made.token} label={t('token.key')} onClose={() => setMade(null)} />}
      <ConfirmDialog open={removing !== null} onOpenChange={(open) => !open && setRemoving(null)} title={t('token.removeTitle', { name: removing?.name ?? '' })} description={t('token.removeText')} confirmLabel={t('delete')} busy={remove.isPending} onConfirm={() => removing && remove.mutate(removing)} />
    </>
  )
}

function TokenDialog({ onClose, onMade }: { onClose: () => void; onMade: (token: ApiToken) => void }) {
  const { t } = useTranslation('settings')
  const id = useId()
  const [name, setName] = useState('')
  const [tried, setTried] = useState(false)
  const create = useAct(() => api.apiTokens.create({ name: name.trim() }), { refresh: [keys.apiTokens()], onDone: onMade })
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('token.add')} description={t('token.addText')} footer={<Button type="submit" form={id} variant="primary" busy={create.isPending}>{t('create')}</Button>}>
      <form id={id} noValidate onSubmit={(e) => { e.preventDefault(); setTried(true); if (name.trim() && !create.isPending) create.mutate() }}>
        <Field label={t('token.name')} error={tried && !name.trim() ? t('nameMissing') : undefined}><Input value={name} maxLength={100} placeholder={t('token.nameExample')} onChange={(e) => setName(e.target.value)} /></Field>
      </form>
    </Dialog>
  )
}

// ----- Firefly -----

function FireflySection({ owners }: { owners: Tenant[] }) {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const [tenantId, setTenantId] = useState(user.personalTenantId)
  const settings = useQuery(queries.firefly(tenantId))
  return (
    <Section title={t('firefly.title')} description={t('firefly.text')}>
      <OwnerSelect label={t('firefly.owner')} tenants={owners} value={tenantId} onChange={setTenantId} />
      <Loaded query={settings} rows={1}>{(data) => <FireflyForm key={`${tenantId}${data.baseUrl}${data.enabled}${data.hasToken}`} tenantId={tenantId} data={data} />}</Loaded>
      {settings.data?.enabled && <OpenSuggestions key={tenantId} tenantId={tenantId} />}
    </Section>
  )
}

function FireflyForm({ tenantId, data }: { tenantId: string; data: Firefly }) {
  const { t } = useTranslation('settings')
  const [enabled, setEnabled] = useState(data.enabled)
  const [url, setUrl] = useState(data.baseUrl)
  const [token, setToken] = useState('')
  const [tried, setTried] = useState(false)
  const save = useAct((on: boolean) => api.firefly.set(tenantId, on ? { enabled: true, baseUrl: url.trim(), ...(token ? { token } : {}) } : { enabled: false, baseUrl: data.baseUrl }), {
    refresh: [keys.firefly(tenantId), keys.fireflySuggestions()], fields: ['baseUrl', 'token'], done: (on) => t(on ? 'firefly.saved' : 'firefly.disabled'),
  })
  const addressError = useAddressError()
  const tokenError = refusal(save.error, 'token')
  const badUrl = !isUrl(url)
  const noToken = !token && !data.hasToken
  useUnsaved(enabled && (url !== data.baseUrl || token !== ''))
  // Whoever switches it off keeps the token. Without one, the person who entered it lost the right.
  const stopped = !data.enabled && !data.hasToken && data.baseUrl !== '' && data.createdBy !== null
  return (
    <form noValidate className="flex max-w-lg flex-col gap-5" onSubmit={(e) => { e.preventDefault(); setTried(true); if (!badUrl && !noToken && !save.isPending) save.mutate(true) }}>
      {stopped && <Banner tone="warn">{data.createdBy?.name ? t('firefly.stopped', { name: data.createdBy.name }) : t('firefly.stoppedUnknown')}</Banner>}
      <Switch label={t('firefly.switch')} checked={enabled} onCheckedChange={(on) => { setEnabled(on); if (!on && data.enabled) save.mutate(false, { onError: () => setEnabled(true) }) }} />
      {enabled && (
        <>
          {data.enabled && <SetUpBy by={data.createdBy} />}
          <Field label={t('firefly.url')} error={tried && badUrl ? t('config.error.url') : addressError(save.error, 'baseUrl')}><Input type="url" autoComplete="off" value={url} placeholder={t('firefly.urlExample')} onChange={(e) => { setUrl(e.target.value); save.reset() }} /></Field>
          <Field label={t('firefly.token')} hint={t(data.hasToken ? 'firefly.tokenKept' : 'firefly.tokenHint')} error={tried && noToken ? t('firefly.tokenMissing') : tokenError && t(tokenError === 'required' ? 'refused.token.required' : 'refused.token.invalid')}><PasswordInput value={token} onChange={(e) => { setToken(e.target.value); save.reset() }} /></Field>
          <Button type="submit" busy={save.isPending} className="self-start">{t('save')}</Button>
        </>
      )}
    </form>
  )
}

const FEW = 8

/** Matches that were not clear enough to be linked by themselves. */
function OpenSuggestions({ tenantId }: { tenantId: string }) {
  const { t } = useTranslation('settings')
  const query = useQuery(queries.fireflySuggestions({ tenant: tenantId }))
  const { accept, dismiss } = useTransactions()
  const [all, setAll] = useState(false)
  return (
    <div className="flex flex-col mt-3 gap-3">
      <div>
        <h3 className="text-base">{t('firefly.open')}</h3>
        {Boolean(query.data?.items.length) && <p className="mt-1 max-w-[62ch] text-sm text-ink-2">{t('firefly.openText')}</p>}
      </div>
      <Loaded query={query} rows={2}>
        {({ items }) =>
          items.length ? (
            <>
              <Rows label={t('firefly.open')}>
                {(all || items.length <= FEW + 1 ? items : items.slice(0, FEW)).map((s) => (
                  <Row
                    key={s.id}
                    title={<Link to="/documents/$documentId" params={{ documentId: s.documentId }} className="hover:underline">{s.documentTitle}</Link>}
                    sub={<TransactionFacts suggestion={s} />}
                    trail={
                      <>
                        <Button size="sm" onClick={() => accept(s)}>{t('document:booking.link')}</Button>
                        <IconButton size="sm" label={t('document:booking.no', { title: s.title })} onClick={() => dismiss(s)}><XIcon /></IconButton>
                      </>
                    }
                  />
                ))}
              </Rows>
              {!all && items.length > FEW + 1 && <Button variant="quiet" size="sm" className="-ml-3 self-start" onClick={() => setAll(true)}>{t('firefly.showAll', { count: items.length })}</Button>}
            </>
          ) : (
            <Nothing>{t('firefly.none')}</Nothing>
          )
        }
      </Loaded>
    </div>
  )
}

// ----- webhooks -----

function Webhooks({ owners }: { owners: Tenant[] }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { tenants } = useMe()
  const hooks = useQuery(queries.webhooks())
  const [adding, setAdding] = useState(false)
  const [secret, setSecret] = useState<string | null>(null)
  const [removing, setRemoving] = useState<Webhook | null>(null)
  const remove = useAct((w: Webhook) => api.webhooks.remove(w.id), { refresh: [keys.webhooks()], done: t('hook.removed'), onDone: () => setRemoving(null) })
  const enable = useAct((w: Webhook) => api.webhooks.enable(w.id), { refresh: [keys.webhooks()], done: t('hook.enabled') })
  const status = (w: Webhook) => {
    // Nobody can switch a webhook off: it lost the person who answers for it, or the server was restored.
    if (!w.enabled) return <span className="text-danger">{t('hook.stopped')}</span>
    if (w.lastStatus === null || !w.lastAt) return t('hook.unused')
    if (w.lastStatus >= 200 && w.lastStatus < 300) return t('hook.ok', { ago: fmt.ago(w.lastAt) })
    return <span className="text-danger">{w.lastStatus ? t('hook.failed', { ago: fmt.ago(w.lastAt), status: w.lastStatus }) : t('hook.unreachable', { ago: fmt.ago(w.lastAt) })}</span>
  }
  return (
    <Block title={t('hook.title')} description={t('hook.text')} action={owners.length > 0 && <Button size="sm" icon={<PlusIcon />} onClick={() => setAdding(true)}>{t('hook.add')}</Button>}>
      <Loaded query={hooks} rows={1}>
        {({ items }) =>
          items.length ? (
            <Rows>
              {items.map((w) => {
                const owner = tenants.find((x) => x.id === w.tenantId)
                return (
                  <Row
                    key={w.id}
                    title={<span className="break-all">{w.url}</span>}
                    sub={<>{owner && <TenantLabel tenant={owner} />}<span className="block">{status(w)}</span>{w.enabled && <SetUpBy by={w.createdBy} />}</>}
                    trail={owner && canManage(owner) && (
                      <>
                        {!w.enabled && <Button size="sm" aria-label={t('hook.enableOne', { url: w.url })} busy={enable.isPending && enable.variables.id === w.id} onClick={() => enable.mutate(w)}>{t('switchOn')}</Button>}
                        <IconButton label={t('hook.remove', { url: w.url })} onClick={() => setRemoving(w)}><Trash2Icon /></IconButton>
                      </>
                    )}
                  />
                )
              })}
            </Rows>
          ) : (
            <Nothing>{t('hook.none')}</Nothing>
          )
        }
      </Loaded>
      {adding && <HookDialog owners={owners} onClose={() => setAdding(false)} onMade={(s) => { setAdding(false); setSecret(s) }} />}
      {secret && <OnceDialog title={t('hook.made')} text={t('hook.once')} value={secret} label={t('hook.secret')} onClose={() => setSecret(null)} />}
      <ConfirmDialog open={removing !== null} onOpenChange={(open) => !open && setRemoving(null)} title={t('hook.removeTitle')} description={t('hook.removeText')} confirmLabel={t('delete')} busy={remove.isPending} onConfirm={() => removing && remove.mutate(removing)} />
    </Block>
  )
}

function HookDialog({ owners, onClose, onMade }: { owners: Tenant[]; onClose: () => void; onMade: (secret: string) => void }) {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const id = useId()
  const [tenantId, setTenantId] = useState(user.personalTenantId)
  const [url, setUrl] = useState('')
  const [tried, setTried] = useState(false)
  const create = useAct(() => api.webhooks.create({ tenantId, url: url.trim() }), { refresh: [keys.webhooks()], fields: ['url'], onDone: (w) => onMade(w.secret) })
  const addressError = useAddressError()
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('hook.add')} description={t('hook.addText')} footer={<Button type="submit" form={id} variant="primary" busy={create.isPending}>{t('create')}</Button>}>
      <form id={id} noValidate className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); setTried(true); if (isUrl(url) && !create.isPending) create.mutate() }}>
        <OwnerSelect label={t('hook.owner')} tenants={owners} value={tenantId} onChange={setTenantId} />
        <Field label={t('hook.url')} error={tried && !isUrl(url) ? t('config.error.url') : addressError(create.error, 'url')}><Input type="url" autoComplete="off" value={url} placeholder={t('hook.urlExample')} onChange={(e) => { setUrl(e.target.value); create.reset() }} /></Field>
      </form>
    </Dialog>
  )
}
