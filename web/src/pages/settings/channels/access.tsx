import { useTranslation } from 'react-i18next'
import type { Channel } from '@/api'
import { CopyValue } from '@/pages/deadlines/calendar'
import { Banner, Button, Dialog } from '@/ui'
import { configText } from './config'

/** The password that the server made with this answer. No later answer has it. */
export const madePassword = (channel: Channel) => configText(channel.config, 'password')

/** What to type into the device: the address as the server completed it, and once the password. */
export function AccessDialog({ channel, onClose }: { channel: Channel; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const password = madePassword(channel)
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('access.title', { name: channel.name })} footer={<Button variant="primary" onClick={onClose}>{t('once.done')}</Button>}>
      <div className="flex flex-col gap-4">
        {password && <Banner tone="warn">{t('access.once')}</Banner>}
        <div>
          <p className="mb-1.5 text-sm font-medium">{t('access.address')}</p>
          <CopyValue value={configText(channel.config, 'address')} label={t('access.address')} />
        </div>
        {password && (
          <div>
            <p className="mb-1.5 text-sm font-medium">{t('access.password')}</p>
            <CopyValue value={password} label={t('access.password')} />
          </div>
        )}
      </div>
    </Dialog>
  )
}
