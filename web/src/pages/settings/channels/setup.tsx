import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Channel } from '@/api'
import { useMe } from '@/app/session'
import { useUnsaved } from '@/app/unsaved'
import { Button, Field, Input, MultiCombobox, Section, toastError } from '@/ui'
import { Area, canManage, OwnerSelect, useAct } from '../parts'
import { refreshShares, useShareTargets } from '../sharing'
import { AccessDialog, madePassword } from './access'
import { checkDraft, CONFIG_KEYS, emptyDraft, knownDomain, serverErrors, toConfig, type SetupKind } from './config'
import { ConfigFields, RuleFields, type Rules } from './form'

/** What people want to do. Printer and mail address end up as the same kind of channel. */
export type Way = 'printer' | 'mail' | 'mailbox' | 'scanner' | 'folder'

/** Ways that are set up on one page. */
export function Setup({ way, kind, onBack }: { way: Way; kind: SetupKind; onBack: () => void }) {
  const { t } = useTranslation('settings')
  const channels = useQuery(queries.channels())
  const [draft, setDraft] = useState(() => emptyDraft(kind))
  const errors = checkDraft(kind, draft)
  return (
    <Area back="channels" title={t(`way.${way}`)} description={t(`way.${way}Text`)}>
      <SetupForm
        kind={kind}
        defaultName={t(`way.${way}Name`)}
        config={() => toConfig(kind, draft)}
        valid={!Object.keys(errors).length}
        dirty={JSON.stringify(draft) !== JSON.stringify(emptyDraft(kind))}
        back={<Button variant="quiet" onClick={onBack}>{t('channel.otherWay')}</Button>}
      >
        {({ tried, error, reset }) => (
          <ConfigFields kind={kind} draft={draft} errors={tried ? { ...serverErrors(error), ...errors } : {}} onChange={(d) => { reset(); setDraft(d) }} domain={knownDomain(channels.data?.items ?? [])} />
        )}
      </SetupForm>
    </Area>
  )
}

type Slot = (form: { tried: boolean; error: unknown; reset: () => void }) => ReactNode

/** Owner, name and rules are asked the same way for everything; the rest comes from the caller. */
export function SetupForm({ kind, defaultName, config, login, valid, dirty, back, first, children }: { kind: SetupKind; defaultName: string; config: () => Channel['config']; login?: string; valid: boolean; dirty: boolean; back: ReactNode; first?: Slot; children?: Slot }) {
  const { t } = useTranslation('settings')
  const navigate = useNavigate()
  const { tenants, user } = useMe()
  const owners = tenants.filter((x) => x.kind !== 'virtual' && canManage(x))
  const [tenantId, setTenantId] = useState(user.personalTenantId)
  const [name, setName] = useState('')
  const [rules, setRules] = useState<Rules>(() => ({ aiPolicy: tenants.find((x) => x.id === user.personalTenantId)?.aiPolicyDefault ?? 'standard', defaultTagIds: [], autoFile: 'off' }))
  const [shareWith, setShareWith] = useState<string[]>([])
  const [tried, setTried] = useState(false)
  const [made, setMade] = useState<Channel | null>(null)
  const targets = useShareTargets(tenantId)
  const title = name.trim() || defaultName

  const saved = useUnsaved(name !== '' || shareWith.length > 0 || dirty)
  const leave = (id: string, view?: string) => {
    saved()
    void navigate({ to: '/settings/$section/$itemId', params: { section: 'channels', itemId: id }, search: view ? { view } : {}, replace: true })
  }
  const create = useAct(
    async () => {
      const channel: Channel = await api.channels.create({ tenantId, kind, name: title, enabled: true, ...rules, config: config(), login })
      // The channel exists by now. A share that fails can be added on its page.
      for (const targetTenantId of shareWith)
        await api.shares.create({ subject: 'channel', subjectId: channel.id, targetTenantId, permission: 'read' }).catch(toastError)
      return channel
    },
    {
      refresh: [keys.channels(), ...refreshShares],
      done: t('channel.created', { name: title }),
      conflict: t('channel.folderTaken'),
      fields: [...CONFIG_KEYS, 'login'],
      onDone: (channel) => (madePassword(channel) ? setMade(channel) : leave(channel.id, channel.config.choose ? 'mails' : undefined)),
    },
  )
  const changeOwner = (id: string) => {
    setTenantId(id)
    // Tags belong to one owner, and a channel is not shared with its own owner.
    setRules((r) => ({ ...r, defaultTagIds: [], aiPolicy: owners.find((o) => o.id === id)?.aiPolicyDefault ?? r.aiPolicy }))
    setShareWith((s) => s.filter((x) => x !== id))
  }
  const slot = { tried, error: create.error, reset: create.reset }
  return (
    <>
      <form
        noValidate
        className="flex flex-col gap-12"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (!valid) requestAnimationFrame(() => document.querySelector<HTMLElement>('form [aria-invalid]')?.focus())
          else if (!create.isPending) create.mutate()
        }}
      >
        {first?.(slot)}
        <div className="flex max-w-lg flex-col gap-5">
          <OwnerSelect label={t('channel.owner')} tenants={owners} value={tenantId} onChange={changeOwner} />
          <Field label={t('name')} hint={t('channel.nameHint')}>
            <Input value={name} maxLength={100} placeholder={defaultName} onChange={(e) => setName(e.target.value)} />
          </Field>
          {children?.(slot)}
        </div>
        <Section title={t('rules.title')} description={t('rules.text')} className="max-w-lg">
          <RuleFields tenantId={tenantId} value={rules} onChange={(c) => setRules((r) => ({ ...r, ...c }))} />
          <Field label={t('rules.share')} hint={t('rules.shareHint')} className="mt-2">
            <MultiCombobox value={shareWith} onChange={setShareWith} {...targets} placeholder={t('rules.shareNone')} />
          </Field>
        </Section>
        <div className="flex flex-wrap gap-2">
          <Button type="submit" variant="primary" busy={create.isPending}>{t('channel.create')}</Button>
          {back}
        </div>
      </form>
      {made && <AccessDialog channel={made} onClose={() => leave(made.id)} />}
    </>
  )
}
