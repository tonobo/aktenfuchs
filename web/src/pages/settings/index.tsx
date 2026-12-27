import { useQuery } from '@tanstack/react-query'
import { Link, useParams } from '@tanstack/react-router'
import { ChevronRightIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries } from '@/api'
import { useMe } from '@/app/session'
import { cn } from '@/lib/cn'
import { useIsWide } from '@/lib/store'
import { Page } from '@/ui'
import { AdminArea } from './admin'
import { AiArea } from './ai'
import { BackupArea } from './backup'
import { AREA_ICONS, areaGroups, isArea, type AreaKey } from './areas'
import { ChannelsArea } from './channels'
import { ExportArea } from './export'
import { IntegrationsArea } from './integrations'
import { JobsArea } from './jobs'
import { WideContext } from './parts'
import { PasswordsArea } from './passwords'
import { PeopleArea } from './people'
import { ProfileArea } from './profile'
import { SharingArea } from './sharing'
import { VocabularyArea } from './vocabulary'

const AREAS: Record<AreaKey, (itemId?: string) => ReactNode> = {
  profile: () => <ProfileArea />,
  ai: () => <AiArea />,
  people: (id) => <PeopleArea itemId={id} />,
  sharing: () => <SharingArea />,
  channels: (id) => <ChannelsArea itemId={id} />,
  passwords: () => <PasswordsArea />,
  vocabulary: () => <VocabularyArea />,
  export: () => <ExportArea />,
  integrations: () => <IntegrationsArea />,
  jobs: () => <JobsArea />,
  admin: (id) => (id === 'backup' ? <BackupArea /> : <AdminArea />),
}

/**
 * Serves `/settings`, one area and one thing in an area. Narrow and wide windows have the same tree:
 * turning a phone must not build an area anew, with what somebody has typed or a key that is shown once.
 */
export function SettingsPage() {
  const { t } = useTranslation('settings')
  const { section, itemId } = useParams({ strict: false })
  const { user } = useMe()
  const wide = useIsWide()
  const chosen = isArea(section, user.isAdmin) ? section : undefined
  const area = chosen ?? (wide ? 'profile' : undefined)
  const menu = wide || !area

  return (
    <WideContext value={wide}>
      <Page title={t('title')} heading={menu} className={menu ? undefined : 'pt-1'}>
        <div className={cn(wide && 'grid grid-cols-[13rem_minmax(0,1fr)] gap-10 lg:grid-cols-[15rem_minmax(0,1fr)] lg:gap-16')}>
          {menu && <AreaMenu current={area} />}
          {area && <div key={`${area}/${itemId}`} className={cn(wide && 'max-w-[44rem] min-w-0 pt-1')}>{AREAS[area](itemId)}</div>}
        </div>
      </Page>
    </WideContext>
  )
}

function AreaMenu({ current }: { current?: AreaKey }) {
  const { t } = useTranslation('settings')
  const { user, waitingAccounts } = useMe()
  const jobs = useQuery(queries.jobs('dead'))
  const channels = useQuery(queries.channels())
  const wide = useIsWide()
  const problems: Partial<Record<AreaKey, number>> = {
    jobs: jobs.data?.items.length,
    channels: channels.data?.items.filter((c) => c.enabled && c.lastError).length,
  }
  return (
    <nav aria-label={t('title')} className="flex flex-col gap-6 self-start md:sticky md:top-[calc(var(--top-h)+1rem)]">
      {areaGroups(user.isAdmin).map((g) => (
        <div key={g.key}>
          <p id={`area-${g.key}`} className="mb-1 text-sm font-medium text-ink-2 md:px-3">{t(`group.${g.key}`)}</p>
          <ul aria-labelledby={`area-${g.key}`} className={cn(!wide && 'divide-y divide-line border-y border-line')}>
            {g.areas.map((a) => {
              const Icon = AREA_ICONS[a]
              const count = problems[a]
              const waiting = a === 'admin' ? waitingAccounts : 0
              return (
                <li key={a}>
                  <Link
                    to="/settings/$section"
                    params={{ section: a }}
                    aria-current={current === a ? 'page' : undefined}
                    className={cn('flex items-center gap-3 text-sm font-semibold', wide ? 'min-h-10 rounded-md px-3' : 'min-h-16 py-3', wide && (current === a ? 'bg-fox-soft text-fox-text' : 'text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink'))}
                  >
                    <Icon aria-hidden className={cn('shrink-0', wide ? 'size-[1.125rem]' : 'size-5.5 text-ink-2')} />
                    <span className="min-w-0 flex-1">
                      <span className={cn('block', !wide && 'text-base')}>{t(`area.${a}.title`)}</span>
                      {!wide && <span className="block font-normal text-ink-2">{t(`area.${a}.short`)}</span>}
                    </span>
                    {count ? (
                      <span className="num grid h-5.5 min-w-5.5 place-items-center rounded-full bg-danger-soft px-1.5 text-xs font-bold text-danger">
                        <span aria-hidden>{count}</span>
                        <span className="sr-only">{t('problems', { count })}</span>
                      </span>
                    ) : null}
                    {waiting ? (
                      <span className="num grid h-5.5 min-w-5.5 place-items-center rounded-full bg-fox px-1.5 text-xs font-bold text-on-fox">
                        <span aria-hidden>{waiting}</span>
                        <span className="sr-only">{t('shell:waitingCount', { count: waiting })}</span>
                      </span>
                    ) : null}
                    {!wide && <ChevronRightIcon aria-hidden className="size-4 shrink-0 text-ink-2" />}
                  </Link>
                </li>
              )
            })}
          </ul>
        </div>
      ))}
    </nav>
  )
}
