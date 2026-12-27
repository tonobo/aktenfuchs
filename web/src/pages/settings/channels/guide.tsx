import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { Channel } from '@/api'
import { CopyValue } from '@/pages/deadlines/calendar'
import { Banner } from '@/ui'
import { configText, senderFor, serverAccess } from './config'

/** Step by step to a printer that sends its scans by mail, with every value to type in. */
export function PrinterGuide({ channel }: { channel: Channel }) {
  const { t } = useTranslation('settings')
  const address = configText(channel.config, 'address')
  const sender = senderFor(channel.config)
  const server = serverAccess(channel.config)
  const login = channel.config.hasPassword === true
  return (
    <ol className="flex flex-col gap-8">
      <Step n={1} title={t('guide.open')}>{t('guide.openText')}</Step>
      <Step n={2} title={t('guide.server')}>
        <p>{t('guide.serverText')}</p>
        {server ? (
          <Values>
            <Value label={t('guide.host')} value={server.host} />
            <Value label={t('guide.port')} value={server.port} />
            {server.security && <Value label={t('guide.security')} value={{ tls: 'SSL/TLS', starttls: 'STARTTLS', none: t('guide.securityNone') }[server.security]} />}
          </Values>
        ) : (
          <Banner className="mt-3">{t('guide.noServer')}</Banner>
        )}
      </Step>
      <Step n={3} title={t(login ? 'guide.login' : 'guide.noLogin')}>
        <p>{t(login ? 'guide.loginText' : 'guide.noLoginText')}</p>
        {login && (
          <Values>
            <Value label={t('guide.user')} value={configText(channel.config, 'username') || address} />
            <Value label={t('guide.password')} note={t('guide.passwordText')} />
          </Values>
        )}
      </Step>
      <Step n={4} title={t('guide.book')}>
        <p>{t('guide.bookText')}</p>
        <Values>
          <Value label={t('guide.sender')} value={sender ?? undefined} note={t('guide.senderAllowed', { list: configText(channel.config, 'allowedSenders').split('\n').join(', ') })} />
          <Value label={t('guide.recipient')} value={address} />
        </Values>
      </Step>
      <Step n={5} title={t('guide.scan')}>{t('guide.scanText')}</Step>
    </ol>
  )
}

function Step({ n, title, children }: { n: number; title: string; children: ReactNode }) {
  return (
    <li className="flex gap-3.5">
      <span aria-hidden className="num grid size-7 shrink-0 place-items-center rounded-full bg-ink text-sm font-bold text-sheet">{n}</span>
      <div className="min-w-0 flex-1 pt-0.5 text-sm">
        <h3 className="text-base">{title}</h3>
        <div className="mt-1 text-ink-2">{children}</div>
      </div>
    </li>
  )
}

const Values = ({ children }: { children: ReactNode }) => <dl className="mt-3 flex flex-col gap-2.5 text-ink">{children}</dl>

function Value({ label, value, note }: { label: string; value?: string; note?: string }) {
  return (
    <div className="grid gap-x-4 gap-y-1 sm:grid-cols-[9rem_minmax(0,1fr)] sm:items-center">
      <dt className="text-sm font-medium text-ink-2">{label}</dt>
      <dd>{value ? <CopyValue value={value} label={label} /> : <span className="text-sm">{note}</span>}</dd>
    </div>
  )
}
