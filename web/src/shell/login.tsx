import { useMutation, useQuery } from '@tanstack/react-query'
import { getRouteApi, useRouter } from '@tanstack/react-router'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, loginUrl, queries } from '@/api'
import { acceptMe } from '@/app/session'
import { setLang, type Lang } from '@/i18n'
import { Fox } from '@/mascot'
import { Badge, Banner, Button, errorText, Field, Input, Segmented, Skeleton, useDocumentTitle } from '@/ui'

const route = getRouteApi('/login')

/**
 * Only paths of this app: a link must not send people elsewhere after signing in.
 * Browsers drop tabs and line breaks, which would turn "/<tab>/host" into "//host".
 */
export const safeNext = (next: string | undefined) => (next && /^\/(?![/\\])[^\t\n\r]*$/.test(next) ? next : '/')

export function LoginScreen() {
  const { t, i18n } = useTranslation('login')
  useDocumentTitle(t('submit'))
  const router = useRouter()
  const search = route.useSearch()
  const next = safeNext(search.next)
  const config = useQuery(queries.authConfig())
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const login = useMutation({
    mutationFn: api.auth.local,
    onSuccess: async (me) => {
      await acceptMe(me)
      router.history.replace(next)
    },
    onError: (err) => {
      if (err instanceof ApiError && err.code === 'approval_pending') router.history.replace(`/waiting?next=${encodeURIComponent(next)}`)
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    login.mutate({ email, password })
  }
  const wrong = login.error instanceof ApiError && login.error.code === 'unauthorized'
  // The last attempt is what counts, so a failed password replaces the message of the sign-in service.
  const failed = search.error && !login.isError ? (i18n.exists(`login:failed.${search.error}`) ? search.error : 'login_failed') : null
  const { oidc, local, demo } = config.data ?? {}

  return (
    <main className="grid min-h-dvh place-items-center px-4 pt-6 pb-10">
      <div className="w-full max-w-sm animate-rise">
        <div className="flex justify-center"><Fox state={login.isPending ? 'search' : login.isError || failed ? 'confused' : 'idle'} size={148} className="-mb-3" /></div>
        <div className="rounded-lg bg-sheet p-6 shadow-lift dark:ring-1 dark:ring-line">
          <h1 className="text-2xl">{t('title')}</h1>
          <p className="mt-1.5 text-ink-2">{t('text')}</p>
          {demo && <Badge tone="spruce" className="mt-3">{t('demo')}</Badge>}
          <div className="mt-6 flex flex-col gap-5">
            {failed && <Banner tone="danger">{t(`failed.${failed}`)}</Banner>}
            {config.isPending && <Skeleton className="h-13 rounded-md" />}
            {config.isError && <Banner tone="danger" action={<Button size="sm" onClick={() => void config.refetch()}>{t('retry')}</Button>}>{errorText(config.error)}</Banner>}
            {config.data && !oidc && !local && <Banner tone="warn">{t('unavailable')}</Banner>}
            {oidc && <Button asChild variant="primary" size="lg" block><a href={loginUrl(next)}>{t('sso')}</a></Button>}
            {oidc && local && (
              <div className="flex items-center gap-3 text-sm text-ink-2 before:h-px before:flex-1 before:bg-line after:h-px after:flex-1 after:bg-line">{t('or')}</div>
            )}
            {local && (
              <form onSubmit={submit} className="flex flex-col gap-4">
                <Field label={t('email')}>
                  <Input type="email" name="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
                </Field>
                <Field label={t('password')} error={login.isError ? (wrong ? t('wrong') : errorText(login.error)) : undefined}>
                  <Input type="password" name="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
                </Field>
                <Button type="submit" variant={oidc ? 'secondary' : 'primary'} size="lg" busy={login.isPending}>{oidc ? t('local') : t('submit')}</Button>
              </form>
            )}
          </div>
        </div>
        <div className="mt-5 flex justify-center">
          <Segmented<Lang> label={t('shell:account.language')} value={i18n.language as Lang} onChange={(l) => void setLang(l)} options={[{ value: 'de', label: 'Deutsch' }, { value: 'en', label: 'English' }]} />
        </div>
      </div>
    </main>
  )
}
