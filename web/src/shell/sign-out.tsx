import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useLogout } from '@/app/session'
import { wouldLose } from '@/app/unsaved'
import { createStore } from '@/lib/store'
import { discardUploads, sendAllUploads, useUploads } from '@/lib/upload'
import { Banner, Button, ConfirmDialog, Dialog, toastError } from '@/ui'

const asking = createStore<'files' | 'unsaved' | null>(null)

/** Signs out at once, unless something would be lost or stay behind. */
export function useSignOut() {
  const logout = useLogout()
  const waiting = useUploads().some((u) => u.state !== 'done')
  return { busy: logout.isPending, signOut: () => (waiting ? asking.set('files') : wouldLose() ? asking.set('unsaved') : logout.mutate()) }
}

/** The questions before signing out. Stands once in the layout. */
export function SignOutDialogs() {
  const { t } = useTranslation('shell')
  const about = asking.use()
  const logout = useLogout()
  return (
    <>
      {about === 'files' && <WaitingFiles />}
      <ConfirmDialog
        open={about === 'unsaved'}
        onOpenChange={(open) => !open && asking.set(null)}
        title={t('unsaved.title')}
        description={t('unsaved.text')}
        confirmLabel={t('signOut.anyway')}
        busy={logout.isPending}
        onConfirm={() => logout.mutate(undefined, { onError: () => asking.set(null) })}
      />
    </>
  )
}

function WaitingFiles() {
  const { t } = useTranslation('shell')
  const logout = useLogout()
  const count = useUploads().filter((u) => u.state !== 'done').length
  const [work, setWork] = useState<'send' | 'keep' | 'discard' | null>(null)
  const [left, setLeft] = useState(0)
  const [unsaved] = useState(wouldLose)
  const go = async (how: 'send' | 'keep' | 'discard') => {
    setWork(how)
    try {
      if (how === 'discard') await discardUploads()
      const rest = how === 'send' ? await sendAllUploads() : 0
      setLeft(rest)
      if (rest) return
      await logout.mutateAsync().catch(() => undefined)
    } catch (err) {
      toastError(err)
    } finally {
      setWork(null)
    }
  }
  return (
    <Dialog open onOpenChange={(open) => !open && !work && asking.set(null)} title={t('signOut.title')} description={t('signOut.text', { count })}>
      <div className="flex flex-col gap-3">
        {unsaved && <Banner tone="warn">{t('unsaved.text')}</Banner>}
        {left > 0 && <Banner tone="danger">{t('signOut.left', { count: left })}</Banner>}
        <Button variant="primary" size="lg" block busy={work === 'send'} disabled={work !== null} onClick={() => void go('send')}>{t('signOut.send')}</Button>
        <Button size="lg" block busy={work === 'keep'} disabled={work !== null} onClick={() => void go('keep')}>{t('signOut.keep')}</Button>
        <p className="-mt-1 text-center text-sm text-ink-2">{t('signOut.keepText')}</p>
        <Button variant="quiet" size="lg" block className="text-danger!" busy={work === 'discard'} disabled={work !== null} onClick={() => void go('discard')}>{t('signOut.discard')}</Button>
      </div>
    </Dialog>
  )
}
