import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { FolderInputIcon, HardDriveUploadIcon, ImportIcon, MailIcon, MailOpenIcon, PlusIcon, PrinterIcon, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { queries, type Channel, type Tenant } from '@/api'
import { useMe } from '@/app/session'
import { NoAiBadge, TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Badge, Button, Section } from '@/ui'
import { Area, canManage, Loaded, RowLink, Rows } from '../parts'
import { channelTarget, health } from './config'
import { ChannelDetail } from './detail'
import { NewChannel } from './new'
import { useDeaf } from './receiver'

export const CHANNEL_ICONS: Record<Channel['kind'], LucideIcon> = { smtp: MailIcon, imap: MailOpenIcon, jmap: MailOpenIcon, watch: FolderInputIcon, escl: PrinterIcon, upload: HardDriveUploadIcon, import: ImportIcon }

export function ChannelsArea({ itemId }: { itemId?: string }) {
  if (itemId === 'new') return <NewChannel />
  return itemId ? <ChannelDetail id={itemId} /> : <ChannelList />
}

function ChannelList() {
  const { t } = useTranslation('settings')
  const { tenants } = useMe()
  const channels = useQuery(queries.channels())
  const owners = tenants.filter((x) => x.kind !== 'virtual')
  const mayAdd = owners.some(canManage)
  return (
    <Area
      title={t('area.channels.title')}
      description={t('area.channels.text')}
      action={mayAdd && <Button asChild variant="primary"><Link to="/settings/$section/$itemId" params={{ section: 'channels', itemId: 'new' }}><PlusIcon aria-hidden />{t('channel.add')}</Link></Button>}
    >
      <Loaded query={channels} rows={5}>
        {({ items }) => owners.map((o) => <OwnerChannels key={o.id} owner={o} items={items.filter((c) => c.tenantId === o.id)} single={owners.length === 1} />)}
      </Loaded>
    </Area>
  )
}

const RANK: Channel['kind'][] = ['smtp', 'imap', 'jmap', 'escl', 'watch', 'upload', 'import']

function OwnerChannels({ owner, items, single }: { owner: Tenant; items: Channel[]; single: boolean }) {
  const { t } = useTranslation('settings')
  if (!items.length) return null
  const rows = (
    <Rows label={owner.name}>
      {[...items].sort((a, b) => RANK.indexOf(a.kind) - RANK.indexOf(b.kind)).map((c) => <ChannelRow key={c.id} channel={c} />)}
    </Rows>
  )
  return single ? rows : <Section title={<TenantLabel tenant={owner} />} description={t('channel.goesTo', { name: owner.name })}>{rows}</Section>
}

function ChannelRow({ channel: c }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  const Icon = CHANNEL_ICONS[c.kind]
  const target = channelTarget(c)
  return (
    <RowLink
      section="channels"
      itemId={c.id}
      lead={<Icon aria-hidden className="size-5 shrink-0 self-start text-ink-2 sm:self-center" />}
      title={c.kind === 'upload' ? t('channel.upload') : c.name}
      sub={
        <>
          {target ? <span className="block">{target}</span> : c.kind === 'upload' ? <span className="block">{t('channel.uploadText')}</span> : null}
          <ChannelStatus channel={c} />
          {(c.aiPolicy === 'none' || c.autoFile === 'always' || c.autoFile === 'confident') && (
            <span className="mt-1.5 flex flex-wrap gap-1.5">
              {c.aiPolicy === 'none' && <NoAiBadge />}
              {c.autoFile !== 'off' && <Badge>{t(`autoFile.${c.autoFile}Badge`)}</Badge>}
            </span>
          )}
        </>
      }
    />
  )
}

export function ChannelStatus({ channel: c }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const deaf = useDeaf()
  const state = health(c)
  if (state !== 'off' && deaf(c)) return <span className="block font-medium text-danger">{t('receiver.title')}</span>
  if (c.kind === 'upload' && state !== 'off') return null
  return (
    <span className={state === 'error' ? 'block font-medium text-danger' : 'block'}>
      {state === 'error' && c.problem ? t(`mailbox.problem.${c.problem}`) : t(`health.${state}`, { ago: c.lastOkAt ? fmt.ago(c.lastOkAt) : '' })}
    </span>
  )
}
