import { useMutation, useQuery } from '@tanstack/react-query'
import { getRouteApi } from '@tanstack/react-router'
import { LogOutIcon } from 'lucide-react'
import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, loginUrl, queries } from '@/api'
import { setLang, type Lang } from '@/i18n'
import { Fox } from '@/mascot'
import { Banner, Button, errorText, Segmented, Skeleton, toastError, useDocumentTitle } from '@/ui'
import { safeNext } from './login'

const route = getRouteApi('/waiting')
const ASK_MS = 4000

/**
 * For somebody whom an admin still has to let in. It stands outside the app, which
 * would ask for things this person may not see, and leaves by itself.
 */
export function WaitingScreen() {
  const { t, i18n } = useTranslation('shell')
  useDocumentTitle(t('waiting.page'))
  const next = safeNext(route.useSearch().next)
  const { data, error, refetch } = useQuery({ ...queries.waiting(), refetchInterval: ASK_MS, refetchOnWindowFocus: 'always' })
  const signedOut = error instanceof ApiError && error.code === 'unauthorized'
  const logout = useMutation({ mutationFn: api.auth.logout, onSuccess: () => location.replace('/login'), onError: toastError })
  const target = data?.waiting === false ? next : signedOut ? `/login?next=${encodeURIComponent(next)}` : null
  useEffect(() => {
    if (target && !logout.isPending && !logout.isSuccess) location.replace(target)
  }, [target, logout.isPending, logout.isSuccess])

  const names = new Intl.ListFormat(i18n.language, { type: 'disjunction' }).format(data?.admins ?? [])
  return (
    <main className="grid min-h-dvh place-items-center px-4 pt-6 pb-10">
      <div className="w-full max-w-sm animate-rise">
        <div className="flex justify-center"><Fox state="idle" size={148} className="-mb-3" /></div>
        <div className="rounded-lg bg-sheet p-6 shadow-lift dark:ring-1 dark:ring-line">
          {data ? (
            <>
              <h1 className="text-2xl text-balance wrap-anywhere">{names && !data.byGroup ? t('waiting.title', { names }) : t('waiting.titleAny')}</h1>
              <p className="mt-2.5 text-ink-2">{t(data.byGroup ? 'waiting.group' : names ? 'waiting.text' : 'waiting.noAdmin')}</p>
              <p className="mt-4 text-sm wrap-anywhere text-ink-2">{t('waiting.as', { name: data.name, email: data.email })}</p>
            </>
          ) : error && !signedOut ? (
            <Banner tone="danger" action={<Button size="sm" onClick={() => void refetch()}>{t('retry')}</Button>}>{errorText(error)}</Banner>
          ) : (
            <Skeleton className="h-32" />
          )}
          <div className="mt-6 flex flex-col gap-3">
            {data?.byGroup && <Button asChild variant="primary" size="lg" block><a href={loginUrl(next)}>{t('waiting.again')}</a></Button>}
            <Button variant="secondary" size="lg" block icon={<LogOutIcon />} busy={logout.isPending} onClick={() => logout.mutate()}>{t('account.logout')}</Button>
          </div>
        </div>
        <div className="mt-5 flex justify-center">
          <Segmented<Lang> label={t('account.language')} value={i18n.language as Lang} onChange={(l) => void setLang(l)} options={[{ value: 'de', label: 'Deutsch' }, { value: 'en', label: 'English' }]} />
        </div>
      </div>
    </main>
  )
}
