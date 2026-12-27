import { useNavigate, useSearch } from '@tanstack/react-router'
import { FolderInputIcon, MailIcon, MailOpenIcon, PrinterIcon, ScanLineIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useMe } from '@/app/session'
import type { SettingsSearch } from '@/router'
import { Section } from '@/ui'
import { Area, Row, RowButton, Rows } from '../parts'
import type { SetupKind } from './config'
import { MailboxSetup } from './mailbox'
import { ReceiverHelp, useDeaf } from './receiver'
import { Setup, type Way } from './setup'

const WAYS: { way: Way; kind: SetupKind; icon: ReactNode }[] = [
  { way: 'mailbox', kind: 'imap', icon: <MailOpenIcon /> },
  { way: 'printer', kind: 'smtp', icon: <PrinterIcon /> },
  { way: 'scanner', kind: 'escl', icon: <ScanLineIcon /> },
  { way: 'mail', kind: 'smtp', icon: <MailIcon /> },
  { way: 'folder', kind: 'watch', icon: <FolderInputIcon /> },
]

/** The steps are in the address, so "back" goes one step back, also on a phone. */
export function NewChannel() {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const deaf = useDeaf()
  const navigate = useNavigate()
  const search: SettingsSearch = useSearch({ strict: false })
  const go = (next: SettingsSearch) => void navigate({ to: '/settings/$section/$itemId', params: { section: 'channels', itemId: 'new' }, search: next })
  const ways = WAYS.filter((w) => w.kind !== 'watch' || user.isAdmin)
  // Back from a sign-in at a provider.
  if (search.way === 'mailbox' || search.login || search.signin) return <MailboxSetup search={search} go={go} />
  const picked = ways.find((w) => w.way === search.way && !deaf(w))
  if (picked) return <Setup key={picked.way} way={picked.way} kind={picked.kind} onBack={() => go({})} />
  return (
    <Area back="channels" title={t('channel.add')} description={t('way.text')}>
      <Rows label={t('channel.add')}>
        {ways.filter((w) => !deaf(w)).map((w) => (
          <RowButton key={w.way} lead={<span aria-hidden className="grid size-11 shrink-0 place-items-center rounded-md bg-fox-soft text-fox-text [&_svg]:size-5">{w.icon}</span>} title={t(`way.${w.way}`)} sub={t(`way.${w.way}Hint`)} onClick={() => go({ way: w.way })} />
        ))}
      </Rows>
      {ways.some(deaf) && (
        <Section title={t('receiver.ways')} description={<>{t('receiver.waysText')} <ReceiverHelp /></>}>
          <Rows label={t('receiver.ways')}>
            {ways.filter(deaf).map((w) => (
              <Row key={w.way} lead={<span aria-hidden className="grid size-11 shrink-0 place-items-center self-start rounded-md bg-press text-ink-2 [&_svg]:size-5">{w.icon}</span>} title={<span className="text-ink-2">{t(`way.${w.way}`)}</span>} sub={t(`way.${w.way}Hint`)} />
            ))}
          </Rows>
        </Section>
      )}
    </Area>
  )
}
