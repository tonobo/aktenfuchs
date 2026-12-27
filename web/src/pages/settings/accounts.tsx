import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type AccessSettings, type AdminUser } from '@/api'
import { useFormat } from '@/lib/format'
import { Banner, Button, Switch, toastError, toastUndo } from '@/ui'
import { Block, Choices, Loaded, Rows, useAct } from './parts'

const REFRESH = [keys.adminUsers(), keys.me(), keys.tips(), keys.directory(), keys.ai()]

/** Who has signed in and still has to be let in. Not there while nobody waits. */
export function WaitingAccounts() {
  const { t } = useTranslation('settings')
  const users = useQuery(queries.adminUsers())
  const access = useQuery(queries.adminAccess())
  const waiting = users.data?.items.filter((u) => u.waitingSince).sort((a, b) => a.waitingSince!.localeCompare(b.waitingSince!)) ?? []
  if (!waiting.length || !access.data) return null
  return (
    <Block title={t('accounts.waiting')} description={t('accounts.waitingText')}>
      <Rows label={t('accounts.waiting')}>{waiting.map((u) => <WaitingAccount key={u.id} user={u} access={access.data} />)}</Rows>
    </Block>
  )
}

function WaitingAccount({ user: u, access }: { user: AdminUser; access: AccessSettings }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const client = useQueryClient()
  const [ai, setAi] = useState(u.aiAllowed)
  const { name } = u
  const aiByGroup = access.aiGroup !== '' && u.hasOidc
  const refresh = () => Promise.all(REFRESH.map((queryKey) => client.invalidateQueries({ queryKey })))
  const approve = useAct(() => api.admin.updateUser(u.id, { disabled: false, ...(aiByGroup ? {} : { aiAllowed: ai }) }), { refresh: REFRESH, done: t('accounts.approved', { name }) })
  const refuse = useAct(() => api.admin.updateUser(u.id, { disabled: true }), {
    refresh: REFRESH,
    onDone: () => toastUndo(t('accounts.refused', { name }), () => void api.admin.updateUser(u.id, { waiting: true }).then(refresh, toastError)),
  })
  const busy = approve.isPending || refuse.isPending
  return (
    <li className="flex flex-col gap-3 py-4">
      <div>
        <p className="font-semibold wrap-anywhere">{name}</p>
        <p className="text-sm wrap-anywhere text-ink-2">{u.email}</p>
        <p className="text-sm text-ink-2">{t('accounts.since', { date: fmt.dateTime(u.waitingSince!) })}</p>
      </div>
      {u.byGroup ? (
        <p className="text-sm text-ink-2">{t('accounts.byGroup', { group: access.approvedGroup })}</p>
      ) : (
        <Switch label={t('accounts.ai')} hint={aiByGroup ? t('accounts.aiByGroup', { group: access.aiGroup }) : t('accounts.aiHint')} checked={ai} disabled={busy || aiByGroup} onCheckedChange={setAi} />
      )}
      <div className="flex gap-3">
        {!u.byGroup && <Button variant="primary" className="max-sm:flex-1" aria-label={t('accounts.approveOne', { name })} busy={approve.isPending} disabled={busy} onClick={() => approve.mutate()}>{t('accounts.approve')}</Button>}
        <Button className="max-sm:flex-1" aria-label={t('accounts.refuseOne', { name })} busy={refuse.isPending} disabled={busy} onClick={() => refuse.mutate()}>{t('accounts.refuse')}</Button>
      </div>
    </li>
  )
}

export function NewAccounts() {
  const { t } = useTranslation('settings')
  const access = useQuery(queries.adminAccess())
  const save = useAct((newAccounts: AccessSettings['newAccounts']) => api.admin.updateAccess({ newAccounts }), { refresh: [keys.adminAccess()], done: t('saved') })
  return (
    <Block title={t('accounts.new')} description={access.data?.approvedGroup ? undefined : t('accounts.newText')}>
      <Loaded query={access} rows={2}>
        {({ newAccounts, approvedGroup }) =>
          approvedGroup ? (
            <Banner title={t('accounts.groupTitle')}>{t('accounts.groupText', { group: approvedGroup })}</Banner>
          ) : (
            <Choices hideLabel label={t('accounts.new')} value={save.isPending ? save.variables : newAccounts} onChange={(v) => save.mutate(v)} options={(['wait', 'start'] as const).map((value) => ({ value, title: t(`accounts.${value}`), hint: t(`accounts.${value}Hint`) }))} />
          )
        }
      </Loaded>
    </Block>
  )
}
