import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { CircleCheckIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type MailAccount, type MailboxLogin, type MailServer } from '@/api'
import { useMe } from '@/app/session'
import type { SettingsSearch } from '@/router'
import { Banner, Button, Checkbox, Spinner } from '@/ui'
import { Area, canManage, Loaded, OwnerSelect, refusal, useAct } from '../parts'
import { SignInButton } from './signin'

/** The way without a password, once we know that the mail server has it. */
export function ServerSignIn({ looking, host, server, onLeave }: { looking: boolean; host?: string; server: { address?: string } & MailServer; onLeave: () => void }) {
  const { t } = useTranslation('settings')
  if (looking) return <p role="status" className="flex items-center gap-2 text-sm text-ink-2"><Spinner />{t('mailbox.serverLooking')}</p>
  if (!host) return null
  const { address, certSha256, allowLocal } = server
  return (
    <>
      <div className="flex flex-col items-start gap-4">
        <p className="text-sm break-words text-ink-2">{t('mailbox.serverText', { host })}</p>
        <SignInButton auth="server" address={address} server={{ host, certSha256, allowLocal }} onLeave={onLeave}>{t('mailbox.serverSignIn')}</SignInButton>
      </div>
      <h2 className="text-sm font-semibold">{t('mailbox.orPassword')}</h2>
    </>
  )
}

/** One sign-in can open several mailboxes. Each becomes a way in of its own. */
export function Accounts({ login, go }: { login: MailboxLogin; go: (next: SettingsSearch) => void }) {
  const { t } = useTranslation('settings')
  const accounts = useQuery(queries.mailAccounts(login.id))
  return (
    <Area back="channels" title={t('mailbox.accountsTitle')} description={t('mailbox.accountsText')}>
      <Loaded query={accounts} rows={2}>{({ items }) => <Pick login={login} accounts={items} go={go} />}</Loaded>
    </Area>
  )
}

function Pick({ login, accounts, go }: { login: MailboxLogin; accounts: MailAccount[]; go: (next: SettingsSearch) => void }) {
  const { t } = useTranslation('settings')
  const navigate = useNavigate()
  const { tenants, user } = useMe()
  const owners = tenants.filter((x) => x.kind !== 'virtual' && canManage(x))
  // The archive of each chosen mailbox.
  const [picked, setPicked] = useState<Record<string, string>>(() => Object.fromEntries(accounts.filter((a) => a.main || accounts.length === 1).map((a) => [a.id, user.personalTenantId])))
  const [tried, setTried] = useState(false)
  const chosen = accounts.filter((a) => picked[a.id])
  const connect = useAct(() => api.mailboxes.connect(login.id, chosen.map((a) => ({ id: a.id, tenantId: picked[a.id] }))), {
    refresh: [keys.channels()],
    fields: ['login'],
    conflict: t('mailbox.accountsThere'),
    done: t('mailbox.accountsDone', { count: chosen.length }),
    onDone: ({ items }) => void navigate(items.length === 1 ? { to: '/settings/$section/$itemId', params: { section: 'channels', itemId: items[0].id }, search: {}, replace: true } : { to: '/settings/$section', params: { section: 'channels' }, replace: true }),
  })
  const pick = (id: string, tenant: string) => setPicked((p) => ({ ...p, [id]: tenant }))
  return (
    <form
      noValidate
      className="flex max-w-lg flex-col gap-6"
      onSubmit={(e) => {
        e.preventDefault()
        setTried(true)
        if (chosen.length && !connect.isPending) connect.mutate()
      }}
    >
      <Banner icon={<CircleCheckIcon aria-hidden className="text-spruce" />}>{t('mailbox.connected', { address: login.username })}</Banner>
      {refusal(connect.error, 'login') && <Banner tone="warn" title={t('mailbox.lateTitle')} action={<Button size="sm" onClick={() => go({ way: 'mailbox' })}>{t('mailbox.startOver')}</Button>}>{t('mailbox.lateText')}</Banner>}
      <ul className="flex flex-col divide-y divide-line">
        {accounts.map((a) => (
          <li key={a.id} className="flex flex-col gap-2 py-2">
            <Checkbox label={a.name} hint={a.main ? t('mailbox.accountMain') : undefined} checked={Boolean(picked[a.id])} onCheckedChange={(on) => pick(a.id, on ? user.personalTenantId : '')} />
            {picked[a.id] && <div className="pb-2 pl-8 empty:hidden"><OwnerSelect label={t('mailbox.accountArchive', { name: a.name })} tenants={owners} value={picked[a.id]} onChange={(id) => pick(a.id, id)} /></div>}
          </li>
        ))}
      </ul>
      {tried && !chosen.length && <p role="alert" className="text-sm text-danger">{t('mailbox.accountsNone')}</p>}
      <p className="text-sm text-ink-2">{t('mailbox.accountsOff')} {t('mailbox.yours')}</p>
      <div className="flex flex-wrap gap-2">
        <Button type="submit" variant="primary" busy={connect.isPending}>{t('mailbox.accountsConnect')}</Button>
        <Button variant="quiet" onClick={() => go({ way: 'mailbox' })}>{t('mailbox.otherMailbox')}</Button>
      </div>
    </form>
  )
}
