import { getRouteApi } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { Page, Tabs } from '@/ui'
import { FilingTab } from './filing'
import type { StatsFilter } from './filters'
import { FipsTab } from './fips'
import { SpendingTab } from './spending'

const route = getRouteApi('/app/stats')
type View = 'spending' | 'filing' | 'fips'
export type StatsState = StatsFilter & { view?: Exclude<View, 'spending'> }

export function StatsPage() {
  const search = route.useSearch()
  const navigate = route.useNavigate()
  return <StatsView search={search} onSearch={(next) => void navigate({ search: ({ tenant }) => ({ ...(tenant ? { tenant } : {}), ...next }), replace: true })} />
}

/** Without the route, so that it can be tested alone. */
export function StatsView({ search, onSearch }: { search: StatsState; onSearch: (next: StatsState) => void }) {
  const { t } = useTranslation('stats')
  const { view, ...filter } = search
  const tab = { filter, onFilter: (next: StatsFilter) => onSearch({ ...next, ...(view ? { view } : {}) }) }
  return (
    <Page title={t('title')}>
      <Tabs<View>
        label={t('title')}
        value={view ?? 'spending'}
        onChange={(next) => onSearch({ from: filter.from, to: filter.to, own: filter.own, ...(next === 'spending' ? {} : { view: next }) })}
        items={[
          { value: 'spending', label: t('tab.spending'), content: <SpendingTab {...tab} /> },
          { value: 'filing', label: t('tab.filing'), content: <FilingTab {...tab} /> },
          { value: 'fips', label: t('tab.fips'), content: <FipsTab {...tab} /> },
        ]}
      />
    </Page>
  )
}
