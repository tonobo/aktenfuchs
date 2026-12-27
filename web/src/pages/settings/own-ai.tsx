import { CheckIcon, CircleAlertIcon, HourglassIcon, KeyRoundIcon, XIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMutation } from '@tanstack/react-query'
import { api, ApiError, keys, type AiTenant, type AiTest, type MyAi, type OwnAi, type OwnAiInput, type OwnAiKind } from '@/api'
import { useFormat } from '@/lib/format'
import { Badge, Banner, Button, ConfirmDialog, Dialog, Field, Input, Select, Sheet, Switch, toastError } from '@/ui'
import { Amount, capText, parseCap, useDecimal } from './amount'
import { Estimate, Meter, Parts } from './ai'
import { Block, Choices, refusal, RowButton, Rows, useAct } from './parts'

const REFRESH = [keys.ai(), keys.me(), keys.tips()]
const URL_LIKE = 'https://ai.example.org/v1'
const FIELDS = ['baseUrl', 'key', 'scanKey', 'modelChat', 'modelExtract']

/** Whom the documents and questions go to, in a word. */
function useProvider() {
  return (own: Pick<OwnAi, 'kind' | 'baseUrl'>) => {
    if (own.kind === 'hetzner') return 'Hetzner'
    try {
      return new URL(own.baseUrl).host
    } catch {
      return own.baseUrl
    }
  }
}

/** Who has decided where the documents of an archive go, and when. */
function useDecided() {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  return (x: AiTenant) => {
    if (!x.setAt) return ''
    const date = fmt.date(x.setAt)
    return x.setByMe ? t('ownAi.setByMe', { date }) : x.setBy ? t('ownAi.setBy', { name: x.setBy, date }) : t('ownAi.setAt', { date })
  }
}

/** The account somebody has at a provider: what it costs, whether it works, and where things go. */
export function OwnUse({ ai, own }: { ai: MyAi; own: OwnAi }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const provider = useProvider()(own)
  const values = { date: fmt.date(ai.resumes), names: ai.admins.length ? fmt.list(ai.admins) : t('aiUse.somebody'), provider }
  const waiting = own.waiting > 0 && ` ${t('aiUse.waiting', { count: own.waiting })}`
  return (
    <div className="flex flex-col gap-6">
      {own.refusal ? (
        <Banner icon={<HourglassIcon aria-hidden />} title={t(`ownAi.${own.refusal}.title`)}>{t(`ownAi.${own.refusal}.text`, values)}{waiting}</Banner>
      ) : own.problem && (
        <Banner tone="warn" title={t('ownAi.broken', values)}>{t(`ownAi.problem.${own.problem}`)} {t('ownAi.brokenText')}{waiting}</Banner>
      )}
      <Meter label={t('ownAi.month', { month: fmt.month(ai.month), provider })} spent={own.spent.total} cap={own.cap} />
      <Parts spent={own.spent} />
      <div className="flex max-w-[62ch] flex-col gap-2 text-sm text-ink-2">
        <p>{t('ownAi.direct', values)}</p>
        <Estimate rate={own.eurPerUsd} guess={!own.priced} />
      </div>
    </div>
  )
}

/** Bring an own AI, change it, and say whose documents it gets. */
export function OwnAiSettings({ ai }: { ai: MyAi }) {
  const { t } = useTranslation('settings')
  const provider = useProvider()
  const decided = useDecided()
  const [open, setOpen] = useState<'setup' | 'cap' | 'remove' | null>(null)
  const [tenant, setTenant] = useState<string | null>(null)
  const remove = useAct(api.ai.removeOwn, { refresh: REFRESH, done: t('ownAi.removed'), onDone: () => setOpen(null) })
  const { own, tenants } = ai
  if (!ai.ownAllowed && !own && tenants.every((x) => x.goes === 'installation')) return null
  const close = () => setOpen(null)
  const chosen = tenants.find((x) => x.id === tenant)
  const goes = (x: AiTenant) => t(`ownAi.goes.${x.goes}`, { owner: x.owner, provider: x.kind && provider({ kind: x.kind, baseUrl: x.baseUrl }) })
  return (
    <>
      <Block title={t('ownAi.title')} description={own ? t('ownAi.has', { provider: provider(own) }) : t('ownAi.text')}>
        {own && (
          <ul className="flex max-w-[62ch] flex-col gap-1.5 text-sm">
            {own.kind === 'other' && <Works ok>{t('ownAi.models', { models: [...new Set([own.modelChat, own.modelExtract])].join(', ') })}</Works>}
            <Works ok={own.meaning}>{t(own.meaning ? 'ownAi.meaning' : 'ownAi.noMeaning')}</Works>
            <Works ok={own.hasScanKey} calm>{t(own.hasScanKey ? 'ownAi.scans' : 'ownAi.noScans')}</Works>
          </ul>
        )}
        <div className="flex flex-wrap gap-2">
          {ai.ownAllowed && <Button icon={<KeyRoundIcon />} onClick={() => setOpen('setup')}>{t(own ? 'ownAi.change' : 'ownAi.setup')}</Button>}
          {own && <Button onClick={() => setOpen('cap')}>{t('ownAi.cap')}</Button>}
          {own && <Button variant="quiet" onClick={() => setOpen('remove')}>{t('ownAi.remove')}</Button>}
        </div>
      </Block>
      {tenants.length > 0 && (
        <Block title={t('ownAi.tenants')} description={t('ownAi.tenantsText')}>
          <Rows label={t('ownAi.tenants')}>
            {tenants.map((x) => (
              <RowButton key={x.id} title={x.name} sub={<>{goes(x)}{!x.person && !x.setByMe && x.setAt && <span className="block">{decided(x)}</span>}{x.others && <span className="block">{t('ownAi.othersOn')}</span>}</>} trail={x.goes === 'stopped' && <Badge tone="warn">{t('ownAi.waits')}</Badge>} onClick={() => setTenant(x.id)} />
            ))}
          </Rows>
        </Block>
      )}
      {open === 'setup' && <Setup own={own} onClose={close} />}
      {open === 'cap' && own && <Cap own={own} onClose={close} />}
      <ConfirmDialog open={open === 'remove'} onOpenChange={(o) => !o && close()} title={t('ownAi.removeTitle')} description={t('ownAi.removeText')} confirmLabel={t('ownAi.remove')} busy={remove.isPending} onConfirm={() => remove.mutate()} />
      {chosen && <TenantSheet key={chosen.id} tenant={chosen} own={own} onClose={() => setTenant(null)} />}
    </>
  )
}

function Works({ ok, calm, children }: { ok: boolean; calm?: boolean; children: string }) {
  return (
    <li className="flex items-start gap-2">
      <span className={ok ? 'mt-0.5 shrink-0 text-spruce [&_svg]:size-4' : 'mt-0.5 shrink-0 text-ink-2 [&_svg]:size-4'}>{ok ? <CheckIcon aria-hidden /> : calm ? <XIcon aria-hidden /> : <CircleAlertIcon aria-hidden />}</span>
      <span className={ok ? undefined : 'text-ink-2'}>{children}</span>
    </li>
  )
}

function Setup({ own, onClose }: { own: OwnAi | null; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const id = useId()
  const [kind, setKind] = useState<OwnAiKind>(own?.kind ?? 'hetzner')
  const [url, setUrl] = useState(own?.baseUrl ?? '')
  const [key, setKey] = useState('')
  const [scanKey, setScanKey] = useState('')
  const [noScans, setNoScans] = useState(false)
  const [chat, setChat] = useState(own?.modelChat ?? '')
  const [extract, setExtract] = useState(own?.modelExtract ?? '')
  const stored = own?.kind === kind && (kind === 'hetzner' || own.baseUrl === url.trim().replace(/\/+$/, ''))
  const input: OwnAiInput = {
    kind, key, ...(kind === 'other' && { baseUrl: url, modelChat: chat, modelExtract: extract }),
    ...(noScans ? { scanKey: '' } : scanKey && { scanKey }),
  }
  const models = useMutation({
    mutationFn: () => api.ai.ownModels(input),
    onError: (err) => { if (!FIELDS.some((f) => refusal(err, f))) toastError(err) },
  })
  const test = useMutation({
    mutationFn: () => api.ai.testOwn(input),
    onError: (err) => { if (!FIELDS.some((f) => refusal(err, f))) toastError(err) },
  })
  const save = useAct(() => api.ai.saveOwn(input), { refresh: REFRESH, done: t('ownAi.saved'), onDone: onClose, fields: FIELDS })
  // What was tested counts only as long as nothing changes.
  const edit = <T,>(set: (value: T) => void) => (value: T) => {
    set(value)
    test.reset()
    save.reset()
  }
  const problem = (field: string) => {
    const code = [test.error, save.error, models.error].map((err) => refusal(err, field)).find(Boolean)
    return code && t([`ownAi.wrong.${field}_${code}`, `ownAi.wrong.${code}`, `ownAi.wrong.${field}`])
  }
  const list = models.data?.items ?? []
  const ready = (key !== '' || stored) && (kind === 'hetzner' || (url.trim() !== '' && chat !== ''))
  const usable = test.data?.usable
  const model = (value: string, set: (v: string) => void, empty?: string) =>
    list.length > 0 ? (
      <Select value={value} onChange={(e) => edit(set)(e.target.value)}>
        <option value="">{empty ?? t('ownAi.choose')}</option>
        {[...new Set([...(value ? [value] : []), ...list])].map((m) => <option key={m} value={m}>{m}</option>)}
      </Select>
    ) : <Input value={value} autoComplete="off" autoCapitalize="none" spellCheck={false} maxLength={200} placeholder={empty} onChange={(e) => edit(set)(e.target.value)} />
  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={t('ownAi.setup')}
      description={t('ownAi.setupText')}
      footer={<Button type="submit" form={id} variant="primary" disabled={!ready} busy={test.isPending || save.isPending}>{t(usable ? 'save' : 'ownAi.test')}</Button>}
    >
      <form id={id} noValidate className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); if (test.isPending || save.isPending) return; if (usable) save.mutate(); else test.mutate() }}>
        <Choices label={t('ownAi.kind')} value={kind} onChange={edit(setKind)} options={[{ value: 'hetzner', title: 'Hetzner', hint: t('ownAi.hetznerHint') }, { value: 'other', title: t('ownAi.other'), hint: t('ownAi.otherHint') }]} />
        {kind === 'other' && <Field label={t('ownAi.url')} hint={t('ownAi.urlHint')} error={problem('baseUrl')}><Input type="url" inputMode="url" autoComplete="off" value={url} placeholder={URL_LIKE} onChange={(e) => { edit(setUrl)(e.target.value); models.reset() }} /></Field>}
        <Field label={t('ownAi.key')} hint={t(stored ? 'ownAi.keyKept' : 'ownAi.keyHint')} error={problem('key')}><Input type="password" autoComplete="off" value={key} onChange={(e) => edit(setKey)(e.target.value)} /></Field>
        {kind === 'other' && (
          <>
            <div className="flex flex-col items-start gap-2">
              <Button size="sm" busy={models.isPending} disabled={!url.trim() || (!key && !stored)} onClick={() => models.mutate()}>{t('ownAi.load')}</Button>
              {models.data && <p role="status" className="text-sm text-ink-2">{list.length ? t('ownAi.loaded', { count: list.length }) : `${t(`ownAi.problem.${models.data.problem ?? 'missing'}`)} ${t('ownAi.type')}`}</p>}
            </div>
            <Field label={t('ownAi.modelChat')} hint={t('ownAi.modelChatHint')} error={problem('modelChat')}>{model(chat, setChat)}</Field>
            <Field label={t('ownAi.modelExtract')} hint={t('ownAi.modelExtractHint')}>{model(extract, setExtract, t('ownAi.same'))}</Field>
          </>
        )}
        {!noScans && <Field label={t('optional', { label: t('ownAi.scanKey') })} hint={t(own?.hasScanKey ? 'ownAi.scanKeyKept' : 'ownAi.scanKeyHint')} error={problem('scanKey')}><Input type="password" autoComplete="off" value={scanKey} onChange={(e) => edit(setScanKey)(e.target.value)} /></Field>}
        {own?.hasScanKey && <Switch label={t('ownAi.dropScans')} hint={t('ownAi.dropScansHint')} checked={noScans} onCheckedChange={edit(setNoScans)} />}
        <div role="status">{test.data && <Result test={test.data} />}</div>
        {save.error instanceof ApiError && save.error.code === 'ai_not_usable' && <Button size="sm" className="self-start" onClick={() => { save.reset(); test.mutate() }}>{t('ownAi.test')}</Button>}
      </form>
    </Dialog>
  )
}

function Result({ test }: { test: AiTest }) {
  const { t } = useTranslation('settings')
  return (
    <Banner tone={test.usable ? 'info' : 'danger'} icon={test.usable ? <CheckIcon aria-hidden /> : undefined} title={t(test.usable ? 'ownAi.usable' : 'ownAi.unusable')}>
      <ul className="mt-1.5 flex flex-col gap-1.5">
        {test.items.map((i) => (
          <li key={i.what} className="flex items-start gap-2">
            <span className="mt-0.5 shrink-0 [&_svg]:size-4">{i.ok ? <CheckIcon aria-label={t('ownAi.ok')} /> : <XIcon aria-label={t('ownAi.fails')} />}</span>
            <span><span className="font-semibold">{t(`ownAi.what.${i.what}`)}</span>{!i.ok && <span className="block">{i.what === 'meaning' ? t('ownAi.meaningMissing') : t(`ownAi.problem.${i.problem ?? 'answer'}`)}</span>}</span>
          </li>
        ))}
      </ul>
    </Banner>
  )
}

function Cap({ own, onClose }: { own: OwnAi; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const id = useId()
  const decimal = useDecimal()
  const [text, setText] = useState(capText(own.cap, decimal))
  const [tried, setTried] = useState(false)
  const cap = parseCap(text)
  const save = useAct(api.ai.capOwn, { refresh: REFRESH, done: t('saved'), onDone: onClose })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()} title={t('ownAi.cap')} description={t('ownAi.capText')} footer={<Button type="submit" form={id} variant="primary" busy={save.isPending}>{t('save')}</Button>}>
      <form id={id} noValidate onSubmit={(e) => { e.preventDefault(); setTried(true); if (cap !== undefined && !save.isPending) save.mutate(cap) }}>
        <Field label={t('aiCosts.ownLabel')} hint={t('aiCosts.capHint')} error={tried && cap === undefined ? t('aiCosts.invalid') : undefined}><Amount value={text} onChange={setText} /></Field>
      </form>
    </Dialog>
  )
}

function TenantSheet({ tenant: x, own, onClose }: { tenant: AiTenant; own: OwnAi | null; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const provider = useProvider()
  const decided = useDecided()(x)
  const save = useAct((body: Parameters<typeof api.ai.tenant>[1]) => api.ai.tenant(x.id, body), { refresh: REFRESH, done: t('saved') })
  const goes = [
    { value: 'installation' as const, title: t('ownAi.toServer'), hint: t('ownAi.toServerHint') },
    ...(own ? [{ value: 'mine' as const, title: t('ownAi.toMine'), hint: t('ownAi.toMineHint', { provider: provider(own) }) }] : []),
    ...(x.goes === 'other' ? [{ value: 'other' as const, title: t('ownAi.toOther', { owner: x.owner }), hint: t('ownAi.toOtherHint', { owner: x.owner, provider: x.kind && provider({ kind: x.kind, baseUrl: x.baseUrl }) }) }] : []),
  ]
  return (
    <Sheet open onOpenChange={(o) => !o && onClose()} title={x.name} description={t('ownAi.tenants')}>
      <div className="flex flex-col gap-6">
        {x.goes === 'stopped' && <Banner tone="warn" title={t('ownAi.stopped')}>{t('ownAi.stoppedText')}</Banner>}
        {(goes.length > 1 || x.goes === 'stopped') && !(x.person && x.goes === 'mine') && (
          <Choices label={t('ownAi.where')} value={x.goes === 'stopped' ? null : x.goes} options={goes} onChange={(v) => { if (v !== 'other') save.mutate({ goes: v }) }} />
        )}
        {!x.person && decided && <p className="text-sm text-ink-2">{decided}</p>}
        <Switch label={t('ownAi.others')} hint={t(x.person ? 'ownAi.othersHint' : 'ownAi.othersHintTenant')} checked={x.others} disabled={save.isPending} onCheckedChange={(others) => save.mutate({ others })} />
      </div>
    </Sheet>
  )
}
