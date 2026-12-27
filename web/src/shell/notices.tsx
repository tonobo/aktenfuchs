import { useMutation, useQuery } from '@tanstack/react-query'
import { Link, useRouterState } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { api, keys, queries } from '@/api'
import { queryClient, useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Banner, Button, toastError } from '@/ui'

const toBackup = { to: '/settings/$section/$itemId', params: { section: 'admin', itemId: 'backup' } } as const

/**
 * The server went back in time, and with it what people have ended since. Everybody confirms it once.
 * As long as the server rests, admins get the way to the list of who has access instead.
 */
export function RestoredBanner() {
  const { t } = useTranslation('shell')
  const { restoredTo, restoredOff, features, user } = useMe()
  const { dateTime, list } = useFormat()
  const backup = useQuery({ ...queries.adminBackup(), enabled: user.isAdmin && restoredTo !== null })
  const seen = useMutation({ mutationFn: api.me.seenRestore, onSuccess: () => queryClient.invalidateQueries({ queryKey: keys.me() }), onError: toastError })
  if (!restoredTo || backup.isLoading) return null
  const rests = backup.data?.notice === 'restored'
  // The server has forgotten all devices. Only the browser knows that it had messages.
  const push = features.push && 'Notification' in window && Notification.permission === 'granted'
  const off = [...restoredOff, ...(push ? ['push' as const] : [])].map((x) => t(`restored.what.${x}`))
  return (
    <div role="status" className="mx-4 mb-2 md:mx-8">
      <Banner tone="warn" title={t('restored.title', { date: dateTime(restoredTo) })}
        action={rests ? <Button asChild size="sm"><Link {...toBackup}>{t('backup.action')}</Link></Button> : (
          <div className="flex flex-wrap gap-2">
            <Button asChild size="sm"><Link to="/settings/$section" params={{ section: 'sharing' }}>{t('restored.shares')}</Link></Button>
            <Button size="sm" busy={seen.isPending} onClick={() => seen.mutate()}>{t('restored.done')}</Button>
          </div>
        )}>
        <p>{t(rests ? 'restored.check' : 'restored.again')}</p>
        {off.length > 0 && <p>{t('restored.off', { list: list(off) })}</p>}
      </Banner>
    </div>
  )
}

/** Admins hear on the start page that documents could be lost. It ends when it is solved, not with a click. */
export function BackupBanner() {
  const { user } = useMe()
  const path = useRouterState({ select: (s) => s.location.pathname })
  return user.isAdmin && path === '/inbox' ? <BackupNotice /> : null
}

function BackupNotice() {
  const { t } = useTranslation('shell')
  const { restoredTo } = useMe()
  const { data } = useQuery(queries.adminBackup())
  if (!data?.notice || (data.notice === 'restored' && restoredTo)) return null // the other banner says it
  return (
    <div role="status" className="mx-4 mb-2 md:mx-8">
      <Banner tone="warn" action={<Button asChild size="sm"><Link {...toBackup}>{t('backup.action')}</Link></Button>}>{t(`backup.${data.notice}`)}</Banner>
    </div>
  )
}
