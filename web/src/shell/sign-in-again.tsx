import { useCallback, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api'
import { giveUpSession, resumeSession, signInAgain } from '@/app/session'
import { Banner, Button, Dialog, toastError } from '@/ui'

/**
 * Stands before a page with unsaved input when the session is over. Signing in happens in
 * another tab, and this one goes on by itself. Closing it leaves time to copy the text.
 */
export function SignInAgain() {
  return signInAgain.use() && <Question />
}

function Question() {
  const { t } = useTranslation('shell')
  const [notYet, setNotYet] = useState(false)
  const look = useCallback((asked: boolean) => {
    resumeSession().catch((err: unknown) => {
      if (!asked) return
      if (err instanceof ApiError && err.code === 'unauthorized') setNotYet(true)
      else toastError(err)
    })
  }, [])
  useEffect(() => {
    const back = () => document.visibilityState === 'visible' && look(false)
    back()
    window.addEventListener('focus', back)
    document.addEventListener('visibilitychange', back)
    return () => {
      window.removeEventListener('focus', back)
      document.removeEventListener('visibilitychange', back)
    }
  }, [look])
  return (
    <Dialog open size="sm" onOpenChange={() => signInAgain.set(false)} title={t('ended.title')} description={t('ended.text')}>
      <div className="flex flex-col gap-3">
        {notYet && <Banner tone="warn">{t('ended.notYet')}</Banner>}
        <Button asChild variant="primary" size="lg" block><a href="/login" target="_blank" rel="noreferrer">{t('ended.signIn')}</a></Button>
        <Button size="lg" block onClick={() => look(true)}>{t('ended.goOn')}</Button>
        <Button variant="quiet" size="lg" block className="text-danger!" onClick={() => void giveUpSession()}>{t('ended.discard')}</Button>
      </div>
    </Dialog>
  )
}
