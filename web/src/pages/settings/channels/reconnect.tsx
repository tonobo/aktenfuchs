import { useNavigate, useSearch } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, type Channel, type ChannelProblem } from '@/api'
import type { SettingsSearch } from '@/router'
import { Banner, Button, Dialog, Field, toast } from '@/ui'
import { refusal, useAct } from '../parts'
import { toConfig, toDraft, type SetupKind } from './config'
import { ALL_FOLDERS, FolderPicker } from './folders'
import { PasswordInput } from './form'
import { mailboxOf, PROVIDERS, reasonOf } from './providers'
import { ProviderGuide, SignInButton, useAdvice } from './signin'

/** The browser is back from the sign-in: takes the new sign-in over, or says why there is none. */
export function SignInResult({ channel }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  const navigate = useNavigate()
  const { login, signin }: SettingsSearch = useSearch({ strict: false })
  const { provider, signer } = mailboxOf(channel)
  const done = useRef('')
  const name = signer ?? PROVIDERS[provider].name
  const clear = () => void navigate({ to: '/settings/$section/$itemId', params: { section: 'channels', itemId: channel.id }, search: {}, replace: true })
  const use = useAct(
    async (id: string) => {
      await api.channels.update(channel.id, { login: id })
      return api.channels.test(channel.id)
    },
    { refresh: [keys.channels(), keys.tips()], fields: ['login'], onDone: (r) => { if (r.ok) toast({ title: t('mailbox.signedIn', { name }), tone: 'success' }); clear() } },
  )
  const { mutate } = use
  useEffect(() => {
    // A sign-in works once.
    if (!login || done.current === login) return
    done.current = login
    mutate(login)
  }, [login, mutate])
  if (use.error) return <Banner tone="warn" title={t('mailbox.notConnected')}>{t(refusal(use.error, 'login') === 'other_mailbox' ? 'mailbox.wrongMailbox' : 'mailbox.lateText')}</Banner>
  if (signin) return <Banner tone="warn" title={t('mailbox.notConnected')} action={<Button size="sm" variant="quiet" onClick={clear}>{t('mailbox.close')}</Button>}>{t(`mailbox.signin.${reasonOf(signin)}`, { name })}</Banner>
  return null
}

/** The mailbox does not let us in any more: what to do, and the button for it. */
export function Reconnect({ channel, kind, problem, manage }: { channel: Channel; kind: SetupKind; problem: ChannelProblem; manage: boolean }) {
  const { t } = useTranslation('settings')
  const advice = useAdvice()
  const { provider, auth, signer } = mailboxOf(channel)
  const [password, setPassword] = useState('')
  const [guide, setGuide] = useState(false)
  const save = useAct(
    async () => {
      if (channel.mine === false) {
        const { username, host, port, url, certSha256 } = channel.config
        const login = await api.mailboxes.login({ provider, kind: kind === 'jmap' ? 'jmap' : 'imap', config: { username, password, ...(provider === 'other' ? { host, port, url, certSha256 } : {}) } })
        if (!login.id) return { ok: false, detail: '', problem: 'login_refused' as const }
        await api.channels.update(channel.id, { login: login.id })
        return api.channels.test(channel.id)
      }
      await api.channels.update(channel.id, { config: { ...toConfig(kind, toDraft(kind, channel.config), channel.config), password } })
      return api.channels.test(channel.id)
    },
    { refresh: [keys.channels(), keys.tips()], onDone: (r) => { if (r.ok) toast({ title: t('mailbox.signedIn', { name: PROVIDERS[provider].name || channel.name }), tone: 'success' }) } },
  )
  const again = problem === 'login_expired' || problem === 'mailbox_refused'
  return (
    <Banner tone="danger" title={t(`mailbox.problem.${problem}`)}>
      <p>{advice(problem, provider, signer)}</p>
      {(problem === 'login_expired' || problem === 'login_refused') && <p className="mt-1 text-ink-2">{t('mailbox.nothingLost')}</p>}
      {manage && auth && again && <div className="mt-3"><SignInButton auth={auth} channelId={channel.id}>{t('mailbox.again', { name: signer })}</SignInButton></div>}
      {manage && !auth && problem === 'login_refused' && (
        <form className="mt-3 flex max-w-lg flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (password && !save.isPending) save.mutate() }}>
          {guide && <ProviderGuide provider={provider} />}
          <Field label={t('mailbox.newPassword')}><PasswordInput value={password} onChange={(e) => setPassword(e.target.value)} /></Field>
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="primary" disabled={!password} busy={save.isPending}>{t('mailbox.signIn')}</Button>
            {PROVIDERS[provider].steps > 0 && !guide && <Button variant="quiet" onClick={() => setGuide(true)}>{t('mailbox.showGuide')}</Button>}
          </div>
        </form>
      )}
    </Banner>
  )
}

/** Next to the field for the folder of a channel. */
export function PickFolder({ channel, value, onChange }: { channel: Channel; value: string; onChange: (folder: string) => void }) {
  const { t } = useTranslation('settings')
  const [open, setOpen] = useState(false)
  const { provider } = mailboxOf(channel)
  return (
    <>
      <Button size="sm" onClick={() => setOpen(true)}>{t('mailbox.fromList')}</Button>
      <Dialog open={open} onOpenChange={setOpen} title={t(provider === 'gmail' ? 'mailbox.whichLabel' : 'mailbox.whichFolder')}>
        <FolderPicker mailbox={{ of: 'channels', id: channel.id }} provider={provider} value={[value]} onChange={([f]) => { onChange(f); setOpen(false) }} />
      </Dialog>
    </>
  )
}

/** Instead of the field for the folder, where a list can be made of several. The value has a line for each. */
export function PickFolders({ channel, value, error, onChange }: { channel: Channel; value: string; error?: string; onChange: (folders: string) => void }) {
  const { t } = useTranslation('settings')
  const [picked, setPicked] = useState<string[] | null>(null)
  const { provider } = mailboxOf(channel)
  const chosen = value.trim() ? value.split('\n') : ['INBOX']
  const nameOf = (f: string) => (f === ALL_FOLDERS ? t('mailbox.allFolders') : f.toUpperCase() === 'INBOX' ? t('mailbox.inbox') : f)
  return (
    <div role="group" aria-label={t('mailbox.folders')} className="flex flex-col items-start gap-2 text-sm">
      <p className="font-semibold">{t('mailbox.folders')}</p>
      <ul className="flex flex-col gap-1 text-ink-2">{chosen.map((f) => <li key={f} className="break-words">{nameOf(f)}</li>)}</ul>
      {error && <p role="alert" className="text-danger">{error}</p>}
      <Button size="sm" onClick={() => setPicked(chosen)}>{t('mailbox.pickFolders')}</Button>
      <Dialog
        open={picked !== null}
        onOpenChange={(open) => { if (!open) setPicked(null) }}
        title={t('mailbox.whichFolders')}
        footer={<Button variant="primary" disabled={!picked?.length} onClick={() => { if (picked) onChange(picked.join('\n')); setPicked(null) }}>{t('mailbox.useFolders')}</Button>}
      >
        <FolderPicker mailbox={{ of: 'channels', id: channel.id }} provider={provider} value={picked ?? []} everything several onChange={setPicked} />
      </Dialog>
    </div>
  )
}
