import { useQuery } from '@tanstack/react-query'
import { AtSignIcon, CircleCheckIcon, MailIcon, ServerIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, queries, type FoundMailbox, type MailboxLogin, type MailProvider } from '@/api'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { useIsWide } from '@/lib/store'
import type { SettingsSearch } from '@/router'
import { Banner, Button, EmptyState, errorText, Field, Input, Section, Segmented, Spinner } from '@/ui'
import { Area, Loaded, refusal, useAct } from '../parts'
import { checkDraft, emptyDraft, FETCHING, PLACE, serverErrors, toConfig, type Draft } from './config'
import { ALL_FOLDERS, FolderPicker, suggestFolder } from './folders'
import { ConfigFields, PasswordInput } from './form'
import { ServerSignIn, Accounts } from './accounts'
import { AUTH_NAME, hostOf, isAuth, isProvider, problemOf, PROVIDER_KEYS, providerOf, PROVIDERS, reasonOf } from './providers'
import { SetupForm } from './setup'
import { OutLink, ProviderGuide, SignInButton, useAdvice, useSignIn } from './signin'

type Steps = { search: SettingsSearch; go: (next: SettingsSearch) => void }
const isAddress = (s: string) => /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(s.trim())

/** The way to Google and back starts the page anew. */
const ADDRESS_KEY = 'af-mailbox-address'
function keep(address: string) {
  try {
    sessionStorage.setItem(ADDRESS_KEY, address)
  } catch {
    // Then it has to be typed again.
  }
}
function kept() {
  try {
    return sessionStorage.getItem(ADDRESS_KEY) ?? ''
  } catch {
    return ''
  }
}

/** Provider, then what this provider needs, then the folder. */
export function MailboxSetup({ search, go }: Steps) {
  const [address, setAddress] = useState(() => (search.signin ? kept() : ''))
  const [found, setFound] = useState<FoundMailbox | null>(null)
  if (search.login) return <Finish key={search.login} id={search.login} go={go} />
  const provider = isProvider(search.provider) ? search.provider : isAuth(search.auth) ? providerOf(search.auth) : null
  if (!provider) return <Choose address={address} setAddress={setAddress} go={go} onFound={setFound} reason={search.signin} />
  return <Login key={provider} provider={provider} found={found} address={address} setAddress={setAddress} go={go} reason={search.signin} />
}

type AddressProps = { address: string; setAddress: (address: string) => void }
const addressInput = { type: 'email', inputMode: 'email', autoComplete: 'email', autoCapitalize: 'none', autoCorrect: 'off', spellCheck: false } as const

const TILE = 'flex min-h-24 w-full flex-col items-start gap-1 rounded-md bg-card p-3.5 text-left shadow-card transition-shadow duration-200 hover:shadow-lift active:bg-press dark:ring-1 dark:ring-line'

/** The mail server of this instance. It knows who signs in there, so nobody has to type an address. */
function ServerTile({ host, name }: { host: string; name: string }) {
  const { t } = useTranslation('settings')
  const signIn = useSignIn('server')
  return (
    <button type="button" aria-busy={signIn.isPending || undefined} onClick={() => { if (!signIn.isPending) signIn.mutate({ host }) }} className={TILE}>
      {signIn.isPending ? <Spinner className="mb-1 size-5" /> : <AtSignIcon aria-hidden className="mb-1 size-5 text-fox-text" />}
      <span className="font-semibold break-words">{name}</span>
      <span className="text-xs break-words text-ink-2">{name === host ? t('mailbox.serverSignIn') : host}</span>
    </button>
  )
}

function Choose({ address, setAddress, go, onFound, reason }: AddressProps & { go: Steps['go']; onFound: (found: FoundMailbox | null) => void; reason?: string }) {
  const { t } = useTranslation('settings')
  const [tried, setTried] = useState(false)
  const ways = useQuery(queries.mailboxWays())
  const find = useAct(() => api.mailboxes.find(address.trim()), {
    refresh: [],
    fields: ['address'],
    onDone: (f) => { onFound(f); go({ way: 'mailbox', provider: f.provider || 'other' }) },
  })
  const wrong = tried && (!isAddress(address) || refusal(find.error, 'address'))
  return (
    <Area back="channels" title={t('way.mailbox')} description={t('way.mailboxText')}>
      {reason && <Banner tone="warn">{t(`mailbox.signin.${reasonOf(reason)}`, { name: '' })}</Banner>}
      <form
        noValidate
        className="flex max-w-lg flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (isAddress(address) && !find.isPending) find.mutate()
        }}
      >
        <Field label={t('mailbox.address')} hint={t('mailbox.addressHint')} error={wrong ? t('config.error.email') : undefined}>
          <Input {...addressInput} value={address} placeholder={t('mailbox.addressExample')} onChange={(e) => { find.reset(); setTried(false); setAddress(e.target.value) }} />
        </Field>
        <Button type="submit" variant="primary" busy={find.isPending} className="self-start">{t('mailbox.next')}</Button>
      </form>
      <Section title={t('mailbox.pick')}>
        <ul className="grid grid-cols-2 gap-2.5 sm:grid-cols-3">
          {ways.data?.server && <li className="flex"><ServerTile {...ways.data.server} /></li>}
          {PROVIDER_KEYS.map((key) => {
            const Icon = key === 'other' ? ServerIcon : PROVIDERS[key].auth ? AtSignIcon : MailIcon
            return (
              <li key={key} className="flex">
                <button type="button" onClick={() => { onFound(null); go({ way: 'mailbox', provider: key }) }} className={TILE}>
                  <Icon aria-hidden className="mb-1 size-5 text-fox-text" />
                  <span className="font-semibold">{PROVIDERS[key].name || t('mailbox.other')}</span>
                  <span className="text-xs break-words text-ink-2">{PROVIDERS[key].domains ?? t('mailbox.otherHint')}</span>
                </button>
              </li>
            )
          })}
        </ul>
      </Section>
    </Area>
  )
}

function Login({ provider, found, address, setAddress, go, reason }: AddressProps & { provider: MailProvider; found: FoundMailbox | null; go: Steps['go']; reason?: string }) {
  const { t } = useTranslation('settings')
  const { user, features } = useMe()
  const ways = useQuery(queries.mailboxWays())
  const [byPassword, setByPassword] = useState(false)
  const [missing, setMissing] = useState(false)
  const p = PROVIDERS[provider]
  const name = p.name || t('mailbox.other')
  const field = (
    <Field label={t('mailbox.address')} error={missing && !isAddress(address) ? t('config.error.email') : undefined}>
      <Input {...addressInput} value={address} placeholder={t('mailbox.addressExample')} onChange={(e) => setAddress(e.target.value)} />
    </Field>
  )
  const back = <Button variant="quiet" onClick={() => go({ way: 'mailbox' })}>{t('mailbox.otherProvider')}</Button>
  const signIn = p.auth && ways.data?.signIn[p.auth]
  const passwords = provider !== 'outlook'
  return (
    <Area back="channels" title={t('mailbox.connect', { name })} description={p.auth ? undefined : t(provider === 'other' ? 'mailbox.otherText' : 'mailbox.guideText')}>
      {reason && <Banner tone="warn" title={t('mailbox.notConnected')}>{t(`mailbox.signin.${reasonOf(reason)}`, { name: p.auth ? AUTH_NAME[p.auth] : provider === 'other' ? t('mailbox.server') : name })}{reason === 'mailbox' && provider === 'outlook' && <> {t('mailbox.outlookImap')}</>}</Banner>}
      {p.auth ? (
        <Loaded query={ways} rows={2}>
          {() => (
            <div className="flex max-w-lg flex-col gap-8">
              {signIn && (
                <div className="flex flex-col gap-4">
                  <p className="text-sm text-ink-2">{t('mailbox.signInText', { name: AUTH_NAME[p.auth!] })}</p>
                  {provider === 'outlook' && <p className="text-sm">{t('mailbox.outlookImap')} {p.help && <OutLink href={p.help}>{t('mailbox.help', { name })}</OutLink>}</p>}
                  {found?.own && <p className="text-sm text-ink-2">{t('mailbox.company')}</p>}
                  {!byPassword && field}
                  <div className="flex flex-wrap gap-2">
                    <SignInButton auth={p.auth!} address={address.trim()} disabled={() => { setMissing(true); return !isAddress(address) }} onLeave={() => keep(address)} />
                    {back}
                  </div>
                  {passwords && <Button variant="quiet" size="sm" aria-expanded={byPassword} className="-ml-3 self-start" onClick={() => setByPassword(!byPassword)}>{t('mailbox.byPassword')}</Button>}
                </div>
              )}
              {!signIn && (
                <Banner tone={passwords ? 'info' : 'warn'} title={passwords ? undefined : t('mailbox.outlookTitle')}>
                  <p>{t(passwords ? 'mailbox.gmailNoSignIn' : 'mailbox.outlookNoSignIn')}</p>
                  {user.isAdmin ? <p className="mt-2"><OutLink href="/api/v1/mailboxes/guide">{t('mailbox.operatorGuide')}</OutLink></p> : !passwords && <p className="mt-2">{t('mailbox.askAdmin')}</p>}
                </Banner>
              )}
              {!signIn && !passwords && (
                <div className="flex flex-col items-start gap-3">
                  <p className="text-sm text-ink-2">{t(features.mail ? 'mailbox.forward' : 'mailbox.forwardElsewhere')}</p>
                  <div className="flex flex-wrap gap-2">{features.mail && <Button onClick={() => go({ way: 'mail' })}>{t('way.mail')}</Button>}{back}</div>
                </div>
              )}
              {passwords && (byPassword || !signIn) && <PasswordLogin provider={provider} found={found} address={address} field={field} setMissing={setMissing} go={go} back={signIn ? null : back} />}
            </div>
          )}
        </Loaded>
      ) : (
        <div className="max-w-lg"><PasswordLogin provider={provider} found={found} address={address} field={field} setMissing={setMissing} go={go} back={back} /></div>
      )}
    </Area>
  )
}

function PasswordLogin({ provider, found, address, field, setMissing, go, back }: { provider: MailProvider; found: FoundMailbox | null; address: string; field: ReactNode; setMissing: (on: boolean) => void; go: Steps['go']; back: ReactNode }) {
  const { t } = useTranslation('settings')
  const advice = useAdvice()
  const other = provider === 'other'
  const p = PROVIDERS[provider]
  const [kind, setKind] = useState<'imap' | 'jmap'>('imap')
  const [draft, setDraft] = useState<Draft>(() => ({ ...emptyDraft('imap'), ...(other && found?.host ? { host: found.host, port: String(found.port) } : {}) }))
  const [tried, setTried] = useState(false)
  // Other mailboxes may have a user name that is no address.
  const full: Draft = { ...draft, username: draft.username || address.trim() }
  const errors = other ? checkDraft(kind, full) : draft.password ? {} : { password: 'required' as const }
  const login = useAct(() => api.mailboxes.login({ provider, kind, config: other ? toConfig(kind, full) : { username: address.trim(), password: draft.password } }), {
    refresh: [],
    fields: ['host', 'port', 'url', 'username', 'password', 'certSha256'],
    onDone: (r) => { if (r.id) go({ way: 'mailbox', login: r.id }) },
  })
  // What the person names goes before what the address says.
  const named = kind === 'jmap' ? hostOf(draft.url) : draft.host !== found?.host ? (draft.host ?? '').trim() : ''
  const place = { ...(named ? { host: named } : {}), ...(draft.certSha256 ? { certSha256: draft.certSha256 } : {}), ...(draft.allowLocal ? { allowLocal: true } : {}) }
  const ask = () => (named || isAddress(address) ? { ...(isAddress(address) ? { address: address.trim() } : {}), ...place } : null)
  const [asked, setAsked] = useState(() => (other ? ask() : null))
  const server = useQuery(queries.mailServer(asked))
  const failed = login.data && 'problem' in login.data ? login.data : null
  const answer = useRef<HTMLDivElement>(null)
  useEffect(() => { if (failed) answer.current?.scrollIntoView?.({ block: 'center' }) }, [failed])
  const change = (d: Draft) => { login.reset(); setDraft(d) }
  const shown = tried ? { ...serverErrors(login.error), ...errors } : {}
  const direct = other && server.data?.host
  return (
    <form
      noValidate
      className="flex flex-col gap-6"
      onBlur={() => { if (other) setAsked(ask()) }}
      onSubmit={(e) => {
        e.preventDefault()
        setTried(true)
        setMissing(true)
        if (isAddress(address) && !Object.keys(errors).length && !login.isPending) login.mutate()
        else requestAnimationFrame(() => document.querySelector<HTMLElement>('form [aria-invalid]')?.focus())
      }}
    >
      <ProviderGuide provider={provider} />
      {other && <ServerSignIn looking={server.isLoading} host={server.data?.host} server={asked ?? {}} onLeave={() => keep(address)} />}
      <div className="flex flex-col gap-5">
        {field}
        {other ? (
          <ConfigFields
            key={kind}
            kind={kind}
            draft={draft}
            errors={{ ...shown, username: undefined }}
            onChange={change}
            omit={FETCHING}
            fold={['username', ...(found?.host && kind === 'imap' ? PLACE : (['port'] as const))]}
            extra={
              <Segmented
                className="self-start"
                label={t('channel.protocol')}
                value={kind}
                onChange={(k) => { setKind(k); change({ ...emptyDraft(k), username: draft.username, password: draft.password }) }}
                options={[{ value: 'imap', label: 'IMAP' }, { value: 'jmap', label: 'JMAP' }]}
              />
            }
          />
        ) : (
          <Field label={t(`mailbox.password.${p.password}`)} hint={p.password === 'plain' ? undefined : t(`mailbox.passwordHint.${p.password}`)} error={shown.password && t(`config.error.${shown.password}`)}>
            <PasswordInput value={draft.password ?? ''} onChange={(e) => change({ ...draft, password: e.target.value })} />
          </Field>
        )}
      </div>
      {failed && (
        // On phones the answer would be hidden below the keyboard and the menu.
        <div ref={answer}><Banner tone="danger" title={t('mailbox.notConnected')}>
          {failed.problem ? advice(failed.problem, provider) : <><p>{t(other ? 'mailbox.unreachableOther' : 'mailbox.unreachable', { name: p.name })}</p>{other && <p className="mt-1 text-ink-2">{t('problem.detail', { detail: failed.detail })}</p>}</>}
        </Banner></div>
      )}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" variant={direct ? 'secondary' : 'primary'} busy={login.isPending}>{t('mailbox.signIn')}</Button>
        {back}
      </div>
    </form>
  )
}

const PERIODS = [7, 30, 365, 0]

function Finish({ id, go }: { id: string; go: Steps['go'] }) {
  const { t } = useTranslation('settings')
  const login = useQuery(queries.mailbox(id))
  const again = <Button variant="primary" onClick={() => go({ way: 'mailbox' })}>{t('mailbox.startOver')}</Button>
  if (login.error instanceof ApiError && login.error.code === 'not_found')
    return <Area back="channels" title={t('way.mailbox')}><EmptyState title={t('mailbox.lateTitle')} action={again}>{t('mailbox.lateText')}</EmptyState></Area>
  if (!login.data) return <Area back="channels" title={t('way.mailbox')}><Loaded query={login}>{() => null}</Loaded></Area>
  if (login.data.auth === 'server') return <Accounts login={login.data} go={go} />
  return <Folder login={login.data} go={go} />
}

function Folder({ login, go }: { login: MailboxLogin; go: Steps['go'] }) {
  const { t } = useTranslation('settings')
  const wide = useIsWide()
  const mailbox = { of: 'mailboxes', id: login.id } as const
  const folders = useQuery(queries.mailFolders(mailbox))
  const [picked, setPicked] = useState<string | null>(null)
  const [days, setDays] = useState(30)
  const [listed, setListed] = useState<boolean | null>(null)
  const folder = picked ?? suggestFolder(folders.data?.items ?? [])
  // An inbox holds everything, a folder made for this only what somebody put there.
  const mixed = ['inbox', 'all', 'archive'].includes(folders.data?.items.find((f) => f.name === folder)?.role ?? '')
  const choose = folder === ALL_FOLDERS || (listed ?? mixed)
  const provider = login.provider
  const name = PROVIDERS[provider].name || t('way.mailboxName')
  return (
    <Area back="channels" title={t(provider === 'gmail' ? 'mailbox.whichLabel' : 'mailbox.whichFolder')} description={t('mailbox.folderText')}>
      <SetupForm
        kind={login.kind}
        login={login.id}
        defaultName={name}
        config={() => ({ folder, sinceDays: days, ...(choose ? { choose } : {}) })}
        valid={folder !== undefined}
        dirty={picked !== null}
        back={<Button variant="quiet" onClick={() => go({ way: 'mailbox' })}>{t('mailbox.otherMailbox')}</Button>}
        first={({ error }) => (
          <div className="flex max-w-lg flex-col gap-6">
            <Banner icon={<CircleCheckIcon aria-hidden className="text-spruce" />}>{t('mailbox.connected', { address: login.username })}</Banner>
            {refusal(error, 'login') && <Banner tone="warn" title={t('mailbox.lateTitle')} action={<Button size="sm" onClick={() => go({ way: 'mailbox' })}>{t('mailbox.startOver')}</Button>}>{t('mailbox.lateText')}</Banner>}
            <p className="-mt-2 text-sm text-ink-2">{t('mailbox.yours')}</p>
            <FolderPicker mailbox={mailbox} provider={provider} value={folder === undefined ? [] : [folder]} everything={login.kind === 'jmap'} onChange={([f]) => setPicked(f)} />
              <div className="flex flex-col gap-2.5">
                <p className="text-sm font-semibold">{t('mailbox.which')}</p>
                {folder !== ALL_FOLDERS && <Segmented className="self-start" label={t('mailbox.which')} value={choose ? 'choose' : 'all'} onChange={(v) => setListed(v === 'choose')} options={[{ value: 'choose', label: t('mailbox.choose') }, { value: 'all', label: t('mailbox.all') }]} />}
                <p className="text-sm text-ink-2">{t(choose ? 'mailbox.chooseText' : 'mailbox.allText')}</p>
              </div>
            <div className="flex flex-col gap-2.5">
              <p className="text-sm font-semibold">{t(choose ? 'mailbox.periodList' : 'mailbox.period')}</p>
              <Segmented className="self-start" label={t(choose ? 'mailbox.periodList' : 'mailbox.period')} value={String(days)} onChange={(v) => setDays(Number(v))} options={PERIODS.map((d) => ({ value: String(d), label: t(`mailbox.days${wide ? '' : 'Short'}.${d}`), title: t(`mailbox.days.${d}`) }))} />
              {folder !== undefined && <Preview id={login.id} folder={folder} days={days} choose={choose} provider={provider} />}
            </div>
          </div>
        )}
      />
    </Area>
  )
}

function Preview({ id, folder, days, choose, provider }: { id: string; folder: string; days: number; choose: boolean; provider: MailProvider }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const advice = useAdvice()
  const look = useQuery(queries.mailPreview(id, folder, days))
  if (look.isPending) return <p role="status" className="flex items-center gap-2 text-sm text-ink-2"><Spinner />{t('mailbox.looking')}</p>
  if (look.error) {
    const problem = problemOf(look.error)
    return <p role="status" className="text-sm text-danger">{problem ? advice(problem, provider) : errorText(look.error)}</p>
  }
  const { mails, withAttachments, more } = look.data
  const number = { count: mails, number: fmt.number(mails) }
  const period = t(`mailbox.within.${days}`)
  return (
    <div role="status" className="rounded-md bg-press px-3.5 py-3 text-sm">
      <p className="font-semibold">{t(choose ? 'mailbox.list' : 'mailbox.first', { ...number, period })}</p>
      <p className="mt-0.5 text-ink-2">
        {choose ? t('mailbox.listText') : mails === 0 ? t('mailbox.firstNone') : withAttachments === mails ? t('mailbox.allAttached') : t(more ? 'mailbox.attachedOfLatest' : 'mailbox.attached', { number: fmt.number(withAttachments) })}
      </p>
    </div>
  )
}
