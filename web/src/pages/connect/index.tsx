import { useMutation, useQuery } from '@tanstack/react-query'
import { useSearch } from '@tanstack/react-router'
import { BanIcon, CheckIcon, EyeOffIcon, SendIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, queries, type ConnectingApp } from '@/api'
import { useMe } from '@/app/session'
import { TenantLabel } from '@/components/document'
import { Fox, type FoxState } from '@/mascot'
import { Banner, Button, Checkbox, errorText, Skeleton, useDocumentTitle } from '@/ui'
import { hostOf, leave } from './leave'

/**
 * Asks whether an app may read the documents. The app is a stranger: its name is
 * a claim, and only the address the browser returns to says who gets access.
 */
export function ConnectPage() {
  const { t } = useTranslation('connect')
  const { request = '' } = useSearch({ strict: false })
  const asked = useQuery({ ...queries.connectRequest(request), retry: false })
  if (asked.isPending) return <Frame fox="search" title={t('loading')}><Skeleton className="h-64 rounded-md" /></Frame>
  if (asked.error) return <Refused error={asked.error} onRetry={() => void asked.refetch()} />
  // The server knows this address as the app's own. Going there is still up to the person.
  if (asked.data.redirect) return <Broken to={asked.data.redirect} />
  return asked.data.app ? <Question app={asked.data.app} request={request} /> : null
}

function Frame({ fox, title, children }: { fox: FoxState; title: string; children: ReactNode }) {
  useDocumentTitle(title)
  return (
    <div className="grid min-h-dvh place-items-center px-4 pt-6 pb-10">
      <div className="w-full max-w-lg animate-rise">
        <div className="flex justify-center"><Fox state={fox} size={120} className="-mb-2.5" /></div>
        <div className="flex flex-col gap-6 rounded-lg bg-sheet p-6 shadow-lift dark:ring-1 dark:ring-line">
          <h1 className="text-2xl break-words">{title}</h1>
          {children}
        </div>
      </div>
    </div>
  )
}

function Refused({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  const { t, i18n } = useTranslation('connect')
  const code = error instanceof ApiError ? error.code : ''
  const known = i18n.exists(`connect:failed.${code}`)
  return (
    <Frame fox="confused" title={t('failed.title')}>
      <p className="text-ink-2">{known ? t(`failed.${code}` as 'failed.unknown_app') : errorText(error)}</p>
      <div className="flex flex-wrap gap-3">
        {!known && <Button variant="primary" onClick={onRetry}>{t('failed.retry')}</Button>}
        <Button asChild><a href="/inbox">{t('home')}</a></Button>
      </div>
    </Frame>
  )
}

function Broken({ to }: { to: string }) {
  const { t } = useTranslation('connect')
  return (
    <Frame fox="confused" title={t('failed.title')}>
      <p className="text-ink-2">{t('failed.request')}</p>
      <div className="flex flex-wrap gap-3">
        <Button onClick={() => leave(to)}>{t('back', { host: hostOf(to) })}</Button>
        <Button asChild><a href="/inbox">{t('home')}</a></Button>
      </div>
    </Frame>
  )
}

function Point({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return <li className="flex gap-3 [&>svg]:mt-0.5 [&>svg]:size-5 [&>svg]:shrink-0">{icon}<span className="min-w-0">{children}</span></li>
}

function Question({ app, request }: { app: ConnectingApp; request: string }) {
  const { t } = useTranslation('connect')
  const { user, tenants } = useMe()
  const [without, setWithout] = useState<string[]>([])
  const chosen = tenants.filter((x) => !without.includes(x.id)).map((x) => x.id)
  const decide = useMutation({
    mutationFn: (allow: boolean) => api.connect.decide({ request, allow, tenants: without.length || tenants.length === 1 ? chosen : null }),
    onSuccess: ({ redirect }) => redirect && leave(redirect),
  })
  const none = tenants.length > 0 && tenants.every((x) => without.includes(x.id))

  if (decide.data)
    return (
      <Frame fox={decide.variables ? 'joy' : 'idle'} title={t(decide.variables ? 'done.allowed' : 'done.refused')}>
        <p className="text-ink-2">{t('done.text')}</p>
        <div className="flex flex-wrap gap-3">
          {decide.data.redirect && <Button onClick={() => leave(decide.data.redirect!)}>{t('back', { host: app.host })}</Button>}
          <Button asChild><a href="/inbox">{t('home')}</a></Button>
        </div>
      </Frame>
    )
  return (
    <Frame fox="idle" title={t('title', { name: app.name })}>
      <div className="flex flex-col gap-2 rounded-md border border-line bg-card px-4 py-3">
        <p className="text-sm text-ink-2">{t(app.device ? 'goes.device' : 'goes.web')}</p>
        <p className="text-lg font-semibold break-all">{app.host}</p>
        {app.describedAt && app.describedAt !== app.host && <p className="text-sm text-ink-2">{t(app.device ? 'describedAt.device' : 'describedAt.web', { host: app.describedAt })}</p>}
      </div>
      <Banner tone="warn">{t(app.device ? 'warn.device' : 'warn.web', { host: app.host })}</Banner>
      <ul className="flex flex-col gap-3 text-sm">
        <Point icon={<CheckIcon aria-hidden className="text-spruce" />}>{t('may')}</Point>
        <Point icon={<BanIcon aria-hidden className="text-ink-2" />}>{t('mayNot')}</Point>
        <Point icon={<EyeOffIcon aria-hidden className="text-ink-2" />}>{t('noAi')}</Point>
        <Point icon={<SendIcon aria-hidden className="text-ink-2" />}>{t('provider')}</Point>
      </ul>
      {tenants.length > 1 && (
        <fieldset>
          <legend className="text-sm font-semibold">{t('whose')}</legend>
          <div className="mt-1 grid sm:grid-cols-2 sm:gap-x-4">
            {tenants.map((x) => (
              <Checkbox key={x.id} checked={!without.includes(x.id)} label={<TenantLabel tenant={x} />} hint={x.kind === 'virtual' ? t('group') : undefined}
                onCheckedChange={(on) => setWithout(on ? without.filter((id) => id !== x.id) : [...without, x.id])} />
            ))}
          </div>
          <p className="text-sm text-ink-2">{none ? t('whoseNone') : without.length ? t('whoseSome') : t('whoseAll')}</p>
        </fieldset>
      )}
      {tenants.length === 1 && <p className="text-sm text-ink-2">{t('whoseOne', { name: tenants[0].name })}</p>}
      {decide.isError && <Banner tone="danger">{errorText(decide.error)}</Banner>}
      <div className="flex flex-col gap-3 sm:flex-row-reverse sm:justify-start">
        <Button variant="primary" size="lg" disabled={none} busy={decide.isPending && decide.variables} onClick={() => decide.mutate(true)}>{t('allow')}</Button>
        <Button size="lg" busy={decide.isPending && !decide.variables} onClick={() => decide.mutate(false)}>{t('refuse')}</Button>
      </div>
      <p className="text-sm text-ink-2">{t('signedIn', { name: user.name })} {t('later')}</p>
    </Frame>
  )
}
