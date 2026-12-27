import { useRouter, type ErrorComponentProps } from '@tanstack/react-router'
import { useEffect, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError, isAway } from '@/api'
import { useUploads } from '@/lib/upload'
import { Fox, type FoxState } from '@/mascot'
import { Button, EmptyState, errorText, useDocumentTitle } from '@/ui'

function Screen({ fox, title, text, action }: { fox: FoxState; title: string; text: string; action: ReactNode }) {
  useDocumentTitle(title)
  return (
    <div className="grid min-h-[80dvh] place-items-center">
      <EmptyState art={<Fox state={fox} size={168} />} title={title} action={action}>{text}</EmptyState>
    </div>
  )
}

export function NotFoundScreen() {
  const { t } = useTranslation('shell')
  return <Screen fox="search" title={t('notFound.title')} text={t('notFound.text')} action={<Button asChild variant="primary"><a href="/inbox">{t('notFound.home')}</a></Button>} />
}

/** Shown instead of a page: no connection, a refusal by the server, or a bug. */
export function ErrorScreen({ error, reset }: ErrorComponentProps) {
  const { t } = useTranslation('shell')
  const router = useRouter()
  const waiting = useUploads().filter((u) => u.state === 'waiting').length
  const offline = isAway(error)
  const retry = () => {
    reset()
    void router.invalidate()
  }
  useEffect(() => {
    if (!offline) return
    const again = () => {
      reset()
      void router.invalidate()
    }
    // `online` only knows about the network, not about the server, so also ask now and then.
    const timer = setInterval(again, 5000)
    window.addEventListener('online', again)
    return () => {
      clearInterval(timer)
      window.removeEventListener('online', again)
    }
  }, [offline, reset, router])

  if (error instanceof ApiError && error.code === 'not_found') return <NotFoundScreen />
  const action = <Button variant="primary" onClick={retry}>{t('retry')}</Button>
  if (offline)
    return <Screen fox="sleep" title={t('offline.title')} text={[t('offline.text'), waiting ? t('offline.waiting', { count: waiting }) : ''].join(' ')} action={action} />
  return <Screen fox="confused" title={t('error.title')} text={error instanceof ApiError ? errorText(error) : t('error.crash')} action={action} />
}
