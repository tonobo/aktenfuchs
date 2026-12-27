import { useTranslation } from 'react-i18next'
import type { Channel } from '@/api'
import { useMe } from '@/app/session'
import { Banner } from '@/ui'
import { OutLink } from './signin'

/** An address of this server at which nothing can arrive, because the server receives no mail. */
export function useDeaf() {
  const { features } = useMe()
  return ({ kind }: Pick<Channel, 'kind'>) => kind === 'smtp' && !features.mail
}

/** Who can switch on receiving, and for those people how. */
export function ReceiverHelp() {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  return user.isAdmin ? <OutLink href="/api/v1/channels/guide">{t('mailbox.operatorGuide')}</OutLink> : <>{t('mailbox.askAdmin')}</>
}

export function DeafNotice() {
  const { t } = useTranslation('settings')
  return (
    <Banner tone="danger" title={t('receiver.title')}>
      <p>{t('receiver.text')}</p>
      <p className="mt-2"><ReceiverHelp /></p>
    </Banner>
  )
}
