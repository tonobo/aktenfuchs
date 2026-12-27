import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate, useSearch } from '@tanstack/react-router'
import { CircleCheckIcon, ListChecksIcon, PlugZapIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Channel, type List, type Tenant } from '@/api'
import { useMe } from '@/app/session'
import { useUnsaved } from '@/app/unsaved'
import { TenantLabel } from '@/components/document'
import { PermissionSelect } from '@/components/document/sharing'
import { useFormat } from '@/lib/format'
import type { SettingsSearch } from '@/router'
import { Banner, Button, ConfirmDialog, EmptyState, Field, Input, Section, Switch, toast, toastError } from '@/ui'
import { Area, Block, canManage, Loaded, Nothing, Row, Rows, useAct } from '../parts'
import { AutoShareDialog, usePermit, useRevoke } from '../sharing'
import { AccessDialog, madePassword } from './access'
import { checkDraft, configText, CONFIG_KEYS, health, isSetupKind, PLACE, serverErrors, SIGNED_IN, toConfig, toDraft, type DraftError, type SetupKind } from './config'
import { ConfigFields, RuleFields } from './form'
import { PrinterGuide } from './guide'
import { ChooseMails } from './mails'
import { mailboxOf } from './providers'
import { PickFolder, PickFolders, Reconnect, SignInResult } from './reconnect'
import { DeafNotice, useDeaf } from './receiver'
import { ScanButton } from './scan'

type Patch = Parameters<typeof api.channels.update>[1]

export function ChannelDetail({ id }: { id: string }) {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const { view }: SettingsSearch = useSearch({ strict: false })
  const channels = useQuery(queries.channels())
  const channel = channels.data?.items.find((c) => c.id === id)
  if (!channels.data) return <Area back="channels" title={t('area.channels.title')}><Loaded query={channels}>{() => null}</Loaded></Area>
  if (!channel) return <Area back="channels" title={t('area.channels.title')}><EmptyState title={t('channel.gone')} /></Area>
  if (view === 'mails' && channel.config.choose) return <ChooseMails channel={channel} />
  return <Detail channel={channel} owner={tenants.find((x) => x.id === channel.tenantId)} />
}

/** Switches and choices apply at once; the list shows the new value before the server answers. */
function usePatch(channel: Channel) {
  const client = useQueryClient()
  return useMutation({
    scope: { id: `channel-${channel.id}` },
    mutationFn: (body: Patch) => api.channels.update(channel.id, body),
    onMutate: async (body) => {
      await client.cancelQueries({ queryKey: keys.channels() })
      const before = client.getQueriesData<List<Channel>>({ queryKey: keys.channels() })
      for (const [key, data] of before) if (data) client.setQueryData(key, { ...data, items: data.items.map((c) => (c.id === channel.id ? { ...c, ...body } : c)) })
      return before
    },
    onError: (err, _body, before) => {
      before?.forEach(([key, data]) => client.setQueryData(key, data))
      toastError(err)
    },
    onSettled: () => client.invalidateQueries({ queryKey: keys.channels() }),
  })
}

function Detail({ channel, owner }: { channel: Channel; owner?: Tenant }) {
  const { t } = useTranslation('settings')
  const patch = usePatch(channel)
  const manage = owner !== undefined && canManage(owner)
  const setup = isSetupKind(channel.kind) ? channel.kind : null
  const deaf = useDeaf()(channel)
  const mailbox = setup === 'imap' || setup === 'jmap'
  // Kept here, because the form starts anew with the new settings.
  const [made, setMade] = useState<Channel | null>(null)
  // Offered right after the switch; nobody can count these documents later.
  const [closed, setClosed] = useState(false)
  return (
    <Area
      back="channels"
      title={channel.kind === 'upload' ? t('channel.upload') : channel.name}
      description={<span className="flex flex-wrap items-center gap-x-2 gap-y-1"><span>{t(`domain:channelKind.${channel.kind}`)}</span>{owner && <TenantLabel tenant={owner} />}</span>}
      action={channel.kind === 'escl' ? <ScanButton channel={channel} variant="primary" /> : undefined}
    >
      {mailbox && manage && <SignInResult channel={channel} />}
      {channel.kind !== 'upload' && channel.kind !== 'import' && <Status channel={channel} manage={manage} onEnable={(enabled) => patch.mutate({ enabled })} />}
      {channel.config.choose === true && manage && channel.mine !== false && (
        <Section title={t('choose.title')} description={t('choose.link')}>
          <div><Button asChild variant="primary"><Link to="/settings/$section/$itemId" params={{ section: 'channels', itemId: channel.id }} search={{ view: 'mails' }}><ListChecksIcon aria-hidden />{t('choose.open')}</Link></Button></div>
        </Section>
      )}
      {channel.kind === 'smtp' && manage && !deaf && <GuideSection channel={channel} />}
      {manage && (
        <Section title={t('rules.title')} description={t('rules.textNew')}>
          <RuleFields tenantId={channel.tenantId} value={channel} chosen={channel.config.choose === true} onChange={(c) => { patch.mutate(c); if (c.aiPolicy) setClosed(c.aiPolicy === 'none') }} />
          {closed && channel.aiPolicy === 'none' && (
            <Banner action={<Button size="sm" onClick={() => patch.mutate({ aiPolicy: 'none', aiExisting: true }, { onSuccess: () => { setClosed(false); toast({ title: t('ai.existingDone'), tone: 'success' }) } })}>{t('ai.existingDo')}</Button>}>{t('ai.existingChannel')}</Banner>
          )}
        </Section>
      )}
      <ChannelShares channel={channel} manage={manage} />
      {mailbox && manage && channel.mine === false && (
        <Section title={t('channel.connection')}><p className="max-w-[62ch] text-sm text-ink-2">{t('mailbox.notMine')}</p></Section>
      )}
      {setup && manage && !(mailbox && channel.mine === false) && <Connection key={JSON.stringify([channel.name, channel.config])} channel={channel} kind={setup} onMade={setMade} />}
      {setup && manage && <DeleteChannel channel={channel} />}
      {made && <AccessDialog channel={made} onClose={() => setMade(null)} />}
    </Area>
  )
}

function Status({ channel, manage, onEnable }: { channel: Channel; manage: boolean; onEnable: (on: boolean) => void }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const test = useAct(() => api.channels.test(channel.id), { refresh: [keys.channels()] })
  const state = health(channel)
  const problem = test.data && !test.isPending ? test.data.problem : channel.problem
  const deaf = useDeaf()(channel)
  const mayTest = manage && channel.enabled
  const button = mayTest && <Button size="sm" icon={<PlugZapIcon />} busy={test.isPending} onClick={() => test.mutate()}>{t('test.button')}</Button>
  return (
    <div className="flex flex-col gap-4">
      {manage && <Switch label={t('channel.enabled')} hint={deaf && channel.enabled ? undefined : t(channel.enabled ? 'channel.enabledHint' : 'channel.disabledHint')} checked={channel.enabled} onCheckedChange={onEnable} />}
      {channel.enabled &&
        (deaf ? (
          <DeafNotice />
        ) : problem && isSetupKind(channel.kind) ? (
          <>
            <Reconnect channel={channel} kind={channel.kind} problem={problem} manage={manage} />
            {button && <div>{button}</div>}
          </>
        ) : test.data && !test.isPending ? (
          <Banner tone={test.data.ok ? 'info' : 'danger'} icon={test.data.ok ? <CircleCheckIcon aria-hidden className="text-spruce" /> : undefined} title={t(test.data.ok ? 'test.ok' : 'test.failed')} action={button}>
            {test.data.ok ? t(`test.${channel.kind}`) : <Problem detail={test.data.detail} kind={channel.kind} />}
          </Banner>
        ) : state === 'error' ? (
          <Banner tone="danger" title={t('health.errorTitle')} action={button}><Problem detail={channel.lastError ?? ''} kind={channel.kind} /></Banner>
        ) : (
          <Banner icon={state === 'ok' ? <CircleCheckIcon aria-hidden className="text-spruce" /> : undefined} action={button}>{t(`health.${state}`, { ago: channel.lastOkAt ? fmt.ago(channel.lastOkAt) : '' })}</Banner>
        ))}
    </div>
  )
}

/** What to do first, then the raw message for whoever has to look deeper. */
function Problem({ detail, kind }: { detail: string; kind: Channel['kind'] }) {
  const { t } = useTranslation('settings')
  return (
    <>
      <p>{t(`problem.${kind}`)}</p>
      {detail && <p className="mt-1 text-ink-2">{t('problem.detail', { detail })}</p>}
    </>
  )
}

function GuideSection({ channel }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  // Open until the first scan has arrived.
  const [open, setOpen] = useState(!channel.lastOkAt)
  return (
    <Block title={t('guide.title')} description={t('guide.text')} action={<Button size="sm" aria-expanded={open} onClick={() => setOpen(!open)}>{t(open ? 'guide.hide' : 'guide.show')}</Button>}>
      {open && <PrinterGuide channel={channel} />}
    </Block>
  )
}

function ChannelShares({ channel, manage }: { channel: Channel; manage: boolean }) {
  const { t } = useTranslation('settings')
  const shares = useQuery(queries.shares())
  const revoke = useRevoke()
  const permit = usePermit()
  const [adding, setAdding] = useState(false)
  const items = shares.data?.items.filter((s) => s.subject === 'channel' && s.subjectId === channel.id) ?? []
  if (!manage && !items.length) return null
  return (
    <Block title={t('rules.share')} description={t('rules.shareText')} action={manage && <Button size="sm" icon={<PlusIcon />} onClick={() => setAdding(true)}>{t('share.button')}</Button>}>
      {items.length ? (
        <Rows>
          {items.map((s) => (
            <Row key={s.id} title={s.targetName} sub={manage ? undefined : t(`domain:permission.${s.permission}`)} trail={manage && (
              <>
                <PermissionSelect value={s.permission} name={s.targetName} disabled={permit.isPending} onChange={(permission) => permit.mutate({ share: s, permission })} />
                <Button variant="quiet" size="sm" aria-label={t('share.revokeOne', { name: s.targetName })} onClick={() => revoke.mutate(s)}>{t('share.revoke')}</Button>
              </>
            )} />
          ))}
        </Rows>
      ) : (
        <Nothing>{t('rules.shareEmpty')}</Nothing>
      )}
      {adding && <AutoShareDialog fixed={{ subject: 'channel', id: channel.id, name: channel.name, tenantId: channel.tenantId }} onClose={() => setAdding(false)} />}
    </Block>
  )
}

function Connection({ channel, kind, onMade }: { channel: Channel; kind: SetupKind; onMade: (channel: Channel) => void }) {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const start = toDraft(kind, channel.config)
  const [name, setName] = useState(channel.name)
  const [draft, setDraft] = useState(start)
  const [tried, setTried] = useState(false)
  const hasPassword = channel.config.hasPassword === true
  const { auth, signer } = mailboxOf(channel)
  const mailbox = kind === 'imap' || kind === 'jmap'
  const [renewing, setRenewing] = useState(false)
  const errors = checkDraft(kind, draft, channel.config)
  const changed = name !== channel.name || JSON.stringify(draft) !== JSON.stringify(start)
  useUnsaved(changed)
  const save = useAct(() => api.channels.update(channel.id, { name: name.trim() || channel.name, config: toConfig(kind, draft, channel.config) }), {
    refresh: [keys.channels()],
    done: t('saved'),
    conflict: t('channel.folderTaken'),
    fields: [...CONFIG_KEYS, 'folders'],
    // The server completes a new address, so it is not the one that was typed.
    onDone: (next) => { if (kind === 'smtp' && (madePassword(next) || configText(next.config, 'address') !== configText(channel.config, 'address'))) onMade(next) },
  })
  const renew = useAct(() => api.channels.update(channel.id, { config: { ...toConfig(kind, start, channel.config), generatePassword: true } }), {
    refresh: [keys.channels()],
    onDone: (next) => { setRenewing(false); onMade(next) },
  })
  const shownErrors: Partial<Record<string, DraftError>> = tried ? { ...serverErrors(save.error), ...errors } : {}
  const setFolder = (folder: string) => { save.reset(); setDraft((d) => ({ ...d, folder })) }
  const folderError = shownErrors.folder ?? shownErrors.folders
  const several = kind === 'jmap' && channel.config.choose === true
  return (
    <Section title={t('channel.connection')} className="max-w-lg">
      <form
        noValidate
        className="flex flex-col gap-5"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (changed && !Object.keys(errors).length && !save.isPending) save.mutate()
        }}
      >
        <Field label={t('name')}><Input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} /></Field>
        {auth && <p className="text-sm text-ink-2">{t('mailbox.signedInAs', { address: configText(channel.config, 'username'), name: signer })}</p>}
        {kind === 'watch' && !user.isAdmin ? (
          <p className="text-sm text-ink-2">{t('config.folderAsk', { path: configText(channel.config, 'path') })}</p>
        ) : (
          <ConfigFields omit={auth ? SIGNED_IN : []} fold={mailbox ? PLACE : []} beside={mailbox ? { folder: <PickFolder channel={channel} value={draft.folder ?? ''} onChange={setFolder} /> } : undefined} instead={several ? { folder: <PickFolders channel={channel} value={draft.folder ?? ''} error={folderError && t(`config.error.${folderError}`)} onChange={setFolder} /> } : undefined} hasPassword={hasPassword} kind={kind} draft={draft} errors={shownErrors} onChange={(d) => { save.reset(); setDraft(d) }} />
        )}
        <Button type="submit" variant={changed ? 'primary' : 'secondary'} disabled={!changed} busy={save.isPending} className="self-start">{t('save')}</Button>
      </form>
      {kind === 'smtp' && <Button variant="quiet" className="-ml-4 mt-4 self-start" onClick={() => setRenewing(true)}>{t('access.renew')}</Button>}
      <ConfirmDialog open={renewing} onOpenChange={setRenewing} title={t('access.renewTitle')} description={t('access.renewText')} confirmLabel={t('access.renew')} busy={renew.isPending} onConfirm={() => renew.mutate()} />
    </Section>
  )
}

function DeleteChannel({ channel }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  const navigate = useNavigate()
  const [asking, setAsking] = useState(false)
  const remove = useAct(() => api.channels.remove(channel.id), {
    // The list loses the channel only after this page is left, or it would say that it is gone.
    refresh: [],
    done: t('channel.deleted', { name: channel.name }),
    onDone: () => void navigate({ to: '/settings/$section', params: { section: 'channels' }, replace: true }).then(() => refresh()),
  })
  const client = useQueryClient()
  const refresh = () => Promise.all([keys.channels(), keys.shares()].map((queryKey) => client.invalidateQueries({ queryKey })))
  return (
    <div className="border-t border-line pt-6">
      <Button variant="quiet" icon={<Trash2Icon />} className="-ml-4 text-danger! hover:bg-danger-soft" onClick={() => setAsking(true)}>{t('channel.delete')}</Button>
      <ConfirmDialog open={asking} onOpenChange={setAsking} title={t('channel.deleteTitle', { name: channel.name })} description={t('channel.deleteText')} confirmLabel={t('delete')} busy={remove.isPending} onConfirm={() => remove.mutate()} />
    </div>
  )
}
