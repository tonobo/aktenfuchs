import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError } from '@/api'
import { setScope } from '@/app/scope'
import { testRouter } from '@/pages/deadlines/test-router'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { StatsView, type StatsState } from './index'

beforeEach(() => {
  useMockServer()
  setScope(null)
})
afterEach(() => void vi.restoreAllMocks())
async function open(search: StatsState = {}, onSearch: (next: StatsState) => void = () => undefined) {
  const { router, element } = testRouter(() => <StatsView search={search} onSearch={onSearch} />)
  await renderWithApp(element)
  return router
}

it('moves between columns with the arrow keys and opens the month in the archive', async () => {
  const user = userEvent.setup()
  const router = await open()
  const chart = await screen.findByRole('group', { name: 'Ausgaben' })
  const stops = () => chart.querySelectorAll('[tabindex="0"]')
  expect(stops()).toHaveLength(1)
  ;(stops()[0] as unknown as HTMLElement).focus()
  await user.keyboard('{ArrowLeft}')
  expect(stops()).toHaveLength(1)
  expect(document.activeElement).toBe(stops()[0])
  await user.keyboard('{Enter}')
  await waitFor(() => expect(router.state.location.pathname).toBe('/archive'))
  const { from, to, amountMin } = router.state.location.search as Record<string, string>
  expect(from).toMatch(/-01$/)
  expect(to?.slice(0, 7)).toBe(from?.slice(0, 7))
  expect(amountMin).toBe('0.01')
})

it('shows the same numbers as a table', async () => {
  const user = userEvent.setup()
  await open()
  await user.click(await screen.findByRole('button', { name: 'Wofür als Tabelle zeigen' }))
  expect(within(screen.getByRole('table', { name: 'Wofür' })).getByText('Strom')).toBeTruthy()
})

it('opens the documents of all owners behind a bar', async () => {
  const user = userEvent.setup()
  const router = await open()
  await user.click(await screen.findByRole('button', { name: /^Einkauf/ }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/archive'))
  const { category } = router.state.location.search as Record<string, string>
  const owners = new Set((await api.documents.list({ category, limit: 200 })).items.map((d) => d.tenantId))
  expect(owners.size).toBeGreaterThan(1)
})

it('opens the documents that came in one way', async () => {
  const user = userEvent.setup()
  const router = await open({ view: 'filing' })
  await user.click(await screen.findByRole('button', { name: /^Kamera/ }))
  await waitFor(() => expect(router.state.location.search).toHaveProperty('source', 'camera'))
})

it('names what has no category or sender, without a way to it', async () => {
  const stats = await api.stats({})
  vi.spyOn(api, 'stats').mockResolvedValue({
    ...stats,
    spendByCategory: [...stats.spendByCategory, { id: null, key: null, categoryName: '–', total: '12.00', currency: 'EUR' }],
    spendByCorrespondent: [{ id: null, name: 'Mehrere', total: '20.00', currency: 'EUR' }, { id: null, name: '–', total: '12.00', currency: 'EUR' }],
  })
  await open()
  const senders = await screen.findByRole('list', { name: 'An wen' })
  expect(within(senders).getByText('Ohne Absender')).toBeTruthy()
  // Without an id, but it stands for several entries of this name.
  expect(within(senders).getAllByRole('button')).toHaveLength(1)
  expect(screen.queryByRole('button', { name: /^Ohne Kategorie/ })).toBeNull()
  expect(screen.queryByText('–')).toBeNull()
})

it('compares with the year before, also what was only there back then', async () => {
  const [stats, more] = await Promise.all([api.stats({}), api.statsSpending({})])
  vi.spyOn(api, 'stats').mockResolvedValue({ ...stats, spendByCategory: stats.spendByCategory.slice(0, 2) })
  vi.spyOn(api, 'statsSpending').mockResolvedValue({
    ...more,
    compared: { from: '2026-01-01', to: '2026-06-30', beforeFrom: '2025-01-01', beforeTo: '2025-06-30' },
    totals: [{ currency: 'EUR', total: '100.00', before: '130.00', count: 4, beforeCount: 5 }],
    categories: [{ id: null, key: 'travel', name: 'Reisen', total: '0.00', before: '30.00', currency: 'EUR' }],
    correspondents: [],
  })
  await open()
  expect(await screen.findByText(/^30,00\s€ weniger als im Jahr davor$/, { selector: 'strong' })).toBeTruthy()
  expect(screen.getByText(/100,00\s€ aus 4 Rechnungen, ein Jahr früher: 130,00\s€ aus 5 Rechnungen/)).toBeTruthy()
  const row = within(screen.getByRole('list', { name: 'Wofür' })).getAllByRole('listitem').at(-1)!
  expect(row.textContent).toMatch(/30,00\s€ weniger/)
  // There are no documents in this period to open.
  expect(within(row).queryByRole('button')).toBeNull()
})

it('says nothing about the year before if there were no bills', async () => {
  const more = await api.statsSpending({})
  vi.spyOn(api, 'statsSpending').mockResolvedValue({ ...more, totals: [{ currency: 'EUR', total: '100.00', before: '0.00', count: 4, beforeCount: 0 }] })
  await open()
  await screen.findByRole('group', { name: 'Ausgaben' })
  expect(screen.queryByText(/im Jahr davor/i)).toBeNull()
})

it('adds up recurring costs per currency and opens all their bills', async () => {
  const user = userEvent.setup()
  const more = await api.statsSpending({})
  const bill = { ...more.recurring[0], every: 'month' as const, varies: false, before: '40.00', since: '2026-03-02', amount: '44.90', perYear: '538.80', first: '2025-01-02', last: '2026-06-02' }
  vi.spyOn(api, 'statsSpending').mockResolvedValue({ ...more, recurring: [bill, { ...bill, name: 'Hoster', currency: 'USD', perYear: '60.00', amount: '5.00', before: undefined, since: null }] })
  const router = await open()
  expect(await screen.findByText(/^etwa 538,80\s€ und 60,00\s\$ im Jahr$/)).toBeTruthy()
  const row = within(screen.getByRole('list', { name: 'Was regelmäßig kommt' })).getAllByRole('button')[0]
  expect(row.textContent).toMatch(/Teurer seit .*40,00\s€/)
  await user.click(row)
  await waitFor(() => expect(router.state.location.search).toMatchObject({ correspondent: bill.correspondentId, from: '2025-01-02', to: '2026-06-02' }))
})

it('lists the documents behind a number', async () => {
  const user = userEvent.setup()
  const router = await open({ view: 'filing' })
  const { items } = await api.statsDocuments('largest')
  await user.click(await screen.findByRole('button', { name: 'Größte Dokumente' }))
  const links = await within(await screen.findByRole('dialog')).findAllByRole('link')
  expect(links).toHaveLength(items.length)
  await user.click(links[0])
  await waitFor(() => expect(router.state.location.pathname).toBe(`/documents/${items[0].id}`))
})

it('asks for the questions of all owners, whatever owner is chosen', async () => {
  setScope(null)
  const fips = vi.spyOn(api, 'statsFips')
  await open({ view: 'fips', own: true })
  expect(await screen.findByText(/nur deine eigenen/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Nur eigene' })).toBeNull()
  expect(Object.keys(fips.mock.calls[0][0]!)).toEqual(['from', 'to'])
})

it('helps when there is nothing to count yet', async () => {
  const stats = await api.stats({})
  vi.spyOn(api, 'stats').mockResolvedValue({ ...stats, documentsPerMonth: [], spendPerMonth: [], spendByCategory: [], spendByCorrespondent: [], bySource: [], ai: [] })
  vi.spyOn(api, 'statsFiling').mockResolvedValue({ filed: 0, waitSeconds: 0, recognized: 0, corrected: 0, deadlinesMet: 0, deadlinesLate: 0, deadlinesOpen: 0, inbox: 0, oldestInbox: null, sharedWithMe: [], sharedByMe: 0, sharedTo: [], storage: [] })
  await open({ view: 'filing' })
  expect((await screen.findByRole('link', { name: 'Dokument hochladen' })).getAttribute('href')).toBe('/upload')
})

it('keeps the period when the tab changes', async () => {
  const user = userEvent.setup()
  const onSearch = vi.fn()
  await open({ from: '2026-01-01', to: '2026-03-31' }, onSearch)
  await user.click(await screen.findByRole('tab', { name: 'Fips' }))
  expect(onSearch).toHaveBeenCalledWith(expect.objectContaining({ view: 'fips', from: '2026-01-01', to: '2026-03-31' }))
})

it('says what went wrong and tries again', async () => {
  const user = userEvent.setup()
  const failed = vi.spyOn(api, 'statsFiling').mockRejectedValueOnce(new ApiError(500, 'internal', ''))
  await open({ view: 'filing' })
  await user.click(await screen.findByRole('button', { name: 'Noch einmal versuchen' }))
  expect(await screen.findByRole('heading', { name: 'Im Moment' })).toBeTruthy()
  expect(failed).toHaveBeenCalledTimes(2)
})
