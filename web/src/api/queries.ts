import { infiniteQueryOptions, keepPreviousData, queryOptions } from '@tanstack/react-query'
import { api, type MailboxRef } from './client'
import type { DeadlineQuery, DocumentFilter, Job, SearchQuery, StatsList, StatsQuery } from './types'

/**
 * One key factory for the whole app. The first element is the resource, so
 * `invalidateQueries({ queryKey: keys.documents() })` reaches every list and detail.
 */
export const keys = {
  authConfig: () => ['authConfig'] as const,
  me: () => ['me'] as const,
  tenants: () => ['tenants'] as const,
  tenant: (id: string) => ['tenants', id] as const,
  directory: () => ['directory'] as const,
  documents: () => ['documents'] as const,
  documentLists: () => ['documents', 'list'] as const,
  documentList: (filter: DocumentFilter) => ['documents', 'list', filter] as const,
  document: (id: string) => ['documents', 'detail', id] as const,
  documentText: (id: string) => ['documents', 'detail', id, 'text'] as const,
  handovers: () => ['handovers'] as const,
  tags: (tenant?: string) => (tenant ? (['tags', tenant] as const) : (['tags'] as const)),
  correspondents: (tenant?: string) => (tenant ? (['correspondents', tenant] as const) : (['correspondents'] as const)),
  categories: (tenant?: string) => (tenant ? (['categories', tenant] as const) : (['categories'] as const)),
  shares: () => ['shares'] as const,
  mailboxes: (...of: string[]) => ['mailboxes', ...of] as const,
  mails: (channel: string) => ['mails', channel] as const,
  channels: (tenant?: string) => (tenant ? (['channels', tenant] as const) : (['channels'] as const)),
  pdfPasswords: () => ['pdfPasswords'] as const,
  search: () => ['search'] as const,
  chats: () => ['chats'] as const,
  chatList: (q: string) => ['chats', 'list', q] as const,
  chat: (id: string) => ['chats', 'detail', id] as const,
  deadlines: () => ['deadlines'] as const,
  calendarToken: () => ['calendarToken'] as const,
  stats: () => ['stats'] as const,
  tips: () => ['tips'] as const,
  stacks: () => ['stacks'] as const,
  duplicates: () => ['duplicates'] as const,
  ai: () => ['ai'] as const,
  aiCosts: () => ['ai', 'costs'] as const,
  jobs: () => ['jobs'] as const,
  webhooks: () => ['webhooks'] as const,
  firefly: (tenant: string) => ['firefly', tenant] as const,
  fireflySuggestions: (of?: { tenant?: string; document?: string }) => (of ? (['fireflySuggestions', of] as const) : (['fireflySuggestions'] as const)),
  exports: () => ['exports'] as const,
  adminUsers: () => ['admin', 'users'] as const,
  adminStatus: () => ['admin', 'status'] as const,
  adminAccess: () => ['admin', 'access'] as const,
  adminBackup: () => ['admin', 'backup'] as const,
  waiting: () => ['waiting'] as const,
  apiTokens: () => ['apiTokens'] as const,
  connectedApps: () => ['connectedApps'] as const,
  connectRequest: (request: string) => ['connectRequest', request] as const,
}

/** Use with `useQuery`, `useSuspenseQuery`, `ensureQueryData` or `getQueryData`. */
export const queries = {
  authConfig: () => queryOptions({ queryKey: keys.authConfig(), queryFn: api.auth.config, staleTime: Infinity }),
  me: () => queryOptions({ queryKey: keys.me(), queryFn: ({ signal }) => api.me.get(signal), staleTime: 60_000 }),
  tenants: () => queryOptions({ queryKey: keys.tenants(), queryFn: api.tenants.list }),
  tenant: (id: string) => queryOptions({ queryKey: keys.tenant(id), queryFn: () => api.tenants.get(id) }),
  directory: () => queryOptions({ queryKey: keys.directory(), queryFn: api.directory }),
  document: (id: string) => queryOptions({ queryKey: keys.document(id), queryFn: ({ signal }) => api.documents.get(id, signal) }),
  documentText: (id: string) => queryOptions({ queryKey: keys.documentText(id), queryFn: () => api.documents.text(id) }),
  handovers: () => queryOptions({ queryKey: keys.handovers(), queryFn: api.handovers.list }),
  tags: (tenant?: string) => queryOptions({ queryKey: keys.tags(tenant), queryFn: () => api.tags.list({ tenant }) }),
  correspondents: (tenant?: string) =>
    queryOptions({ queryKey: keys.correspondents(tenant), queryFn: () => api.correspondents.list({ tenant }) }),
  categories: (tenant?: string) => queryOptions({ queryKey: keys.categories(tenant), queryFn: () => api.categories.list({ tenant }) }),
  shares: () => queryOptions({ queryKey: keys.shares(), queryFn: api.shares.list }),
  mailboxWays: () => queryOptions({ queryKey: keys.mailboxes('ways'), queryFn: api.mailboxes.ways }),
  mailbox: (id: string) => queryOptions({ queryKey: keys.mailboxes(id), queryFn: () => api.mailboxes.get(id), staleTime: Infinity }),
  mailServer: (body: Parameters<typeof api.mailboxes.server>[0] | null) => queryOptions({ queryKey: keys.mailboxes('server', JSON.stringify(body)), queryFn: () => api.mailboxes.server(body!), enabled: body !== null, staleTime: 300_000, retry: false }),
  mailAccounts: (id: string) => queryOptions({ queryKey: keys.mailboxes(id, 'accounts'), queryFn: () => api.mailboxes.accounts(id), staleTime: Infinity }),
  mailFolders: (of: MailboxRef) => queryOptions({ queryKey: keys.mailboxes(of.id, 'folders'), queryFn: () => api.mailFolders.list(of), staleTime: 60_000 }),
  mailPreview: (id: string, folder: string, sinceDays: number) =>
    queryOptions({ queryKey: keys.mailboxes(id, 'preview', folder, String(sinceDays)), queryFn: ({ signal }) => api.mailboxes.preview(id, { folder, sinceDays }, signal), staleTime: 60_000 }),
  /** Asks again while the server is still at work. */
  mailChoices: (channel: string) =>
    queryOptions({
      queryKey: [...keys.mails(channel), 'choices'] as const,
      queryFn: () => api.channelMails.choices(channel),
      retry: false,
      refetchInterval: ({ state: { data: d } }) => (d && (!d.listed || d.waiting > 0 || (d.judging && (d.open > 0 || (d.sifting && d.unsifted > 0)))) ? (d.waits ? 60_000 : 4000) : false),
    }),
  /** Kept for a short time only, and never asked for again by itself: the mail server has to send all of it. */
  mailLook: (channel: string, key: string) =>
    queryOptions({ queryKey: ['mail-look', channel, key] as const, queryFn: ({ signal }) => api.channelMails.look(channel, key, signal), staleTime: Infinity, gcTime: 60_000 }),
  mailSenders: (channel: string, choice: string, q: string) =>
    queryOptions({ queryKey: [...keys.mails(channel), 'senders', choice, q] as const, queryFn: ({ signal }) => api.channelMails.senders(channel, { choice, q: q || undefined }, signal) }),
  channels: (tenant?: string) => queryOptions({ queryKey: keys.channels(tenant), queryFn: () => api.channels.list({ tenant }) }),
  pdfPasswords: () => queryOptions({ queryKey: keys.pdfPasswords(), queryFn: () => api.pdfPasswords.list() }),
  quickSearch: (q: string) =>
    queryOptions({
      queryKey: [...keys.search(), 'quick', q] as const,
      queryFn: ({ signal }) => api.search.quick(q, signal),
      enabled: q.trim().length > 1,
      placeholderData: keepPreviousData,
    }),
  chats: (q = '') => queryOptions({ queryKey: keys.chatList(q), queryFn: () => api.chats.list({ q }) }),
  chat: (id: string) => queryOptions({ queryKey: keys.chat(id), queryFn: () => api.chats.get(id) }),
  deadlines: (range: DeadlineQuery = {}) =>
    queryOptions({ queryKey: [...keys.deadlines(), range] as const, queryFn: () => api.deadlines.list(range) }),
  calendarToken: () => queryOptions({ queryKey: keys.calendarToken(), queryFn: api.calendarToken.get }),
  stats: (query: StatsQuery = {}) => queryOptions({ queryKey: [...keys.stats(), query] as const, queryFn: () => api.stats(query), placeholderData: keepPreviousData }),
  statsSpending: (query: StatsQuery = {}) => queryOptions({ queryKey: [...keys.stats(), 'spending', query] as const, queryFn: () => api.statsSpending(query), placeholderData: keepPreviousData }),
  statsFiling: (query: StatsQuery = {}) => queryOptions({ queryKey: [...keys.stats(), 'filing', query] as const, queryFn: () => api.statsFiling(query), placeholderData: keepPreviousData }),
  statsFips: (query: StatsQuery = {}) => queryOptions({ queryKey: [...keys.stats(), 'fips', query] as const, queryFn: () => api.statsFips(query), placeholderData: keepPreviousData }),
  statsDocuments: (list: StatsList, query: StatsQuery = {}) => queryOptions({ queryKey: [...keys.stats(), 'documents', list, query] as const, queryFn: () => api.statsDocuments(list, query) }),
  ai: () => queryOptions({ queryKey: [...keys.ai(), 'mine'] as const, queryFn: api.ai.mine, staleTime: 60_000 }),
  aiCosts: () => queryOptions({ queryKey: keys.aiCosts(), queryFn: api.ai.costs }),
  tips: () => queryOptions({ queryKey: keys.tips(), queryFn: api.tips.list, staleTime: 5 * 60_000 }),
  stacks: () => queryOptions({ queryKey: keys.stacks(), queryFn: api.stacks.list }),
  duplicates: () => queryOptions({ queryKey: keys.duplicates(), queryFn: api.duplicates.list }),
  jobs: (state?: Job['state']) => queryOptions({ queryKey: [...keys.jobs(), state] as const, queryFn: () => api.jobs.list({ state }) }),
  webhooks: () => queryOptions({ queryKey: keys.webhooks(), queryFn: () => api.webhooks.list() }),
  firefly: (tenant: string) => queryOptions({ queryKey: keys.firefly(tenant), queryFn: () => api.firefly.get(tenant) }),
  fireflySuggestions: (of: { tenant?: string; document?: string }) => queryOptions({ queryKey: keys.fireflySuggestions(of), queryFn: () => api.firefly.suggestions(of) }),
  exports: () => queryOptions({ queryKey: keys.exports(), queryFn: api.exports.list }),
  adminUsers: () => queryOptions({ queryKey: keys.adminUsers(), queryFn: api.admin.users }),
  adminStatus: () => queryOptions({ queryKey: keys.adminStatus(), queryFn: api.admin.status }),
  connectedApps: () => queryOptions({ queryKey: keys.connectedApps(), queryFn: api.connectedApps.list }),
  connectRequest: (request: string) => queryOptions({ queryKey: keys.connectRequest(request), queryFn: () => api.connect.request(request), staleTime: Infinity }),
  adminAccess: () => queryOptions({ queryKey: keys.adminAccess(), queryFn: api.admin.access }),
  adminBackup: () => queryOptions({ queryKey: keys.adminBackup(), queryFn: api.admin.backup }),
  backupSnapshots: (id: string) => queryOptions({ queryKey: [...keys.adminBackup(), 'snapshots', id], queryFn: () => api.backup.snapshots(id) }),
  adminBackupReview: () => queryOptions({ queryKey: [...keys.adminBackup(), 'review'], queryFn: api.admin.backupReview }),
  waiting: () => queryOptions({ queryKey: keys.waiting(), queryFn: ({ signal }) => api.auth.waiting(signal), staleTime: 0 }),
  apiTokens: () => queryOptions({ queryKey: keys.apiTokens(), queryFn: api.apiTokens.list }),
}

/** Cursor-paged lists, for `useInfiniteQuery`. */
export const infinite = {
  documents: (filter: DocumentFilter, limit = 50) =>
    infiniteQueryOptions({
      queryKey: keys.documentList(filter),
      queryFn: ({ pageParam, signal }) => api.documents.list({ ...filter, cursor: pageParam, limit }, signal),
      initialPageParam: undefined as string | undefined,
      getNextPageParam: (last) => last.nextCursor ?? undefined,
      placeholderData: keepPreviousData,
    }),
  mails: (channel: string, filter: { choice: string; sender?: string; q: string }) =>
    infiniteQueryOptions({
      queryKey: [...keys.mails(channel), 'list', filter] as const,
      queryFn: ({ pageParam, signal }) => api.channelMails.list(channel, { ...filter, q: filter.q || undefined, cursor: pageParam, limit: 50 }, signal),
      initialPageParam: undefined as string | undefined,
      getNextPageParam: (last) => last.nextCursor ?? undefined,
    }),
  search: (query: SearchQuery, limit = 50) =>
    infiniteQueryOptions({
      queryKey: [...keys.search(), 'full', query] as const,
      queryFn: ({ pageParam, signal }) => api.search.run({ ...query, cursor: pageParam, limit }, signal),
      initialPageParam: undefined as string | undefined,
      getNextPageParam: (last) => last.nextCursor ?? undefined,
      enabled: query.q.trim() !== '',
      placeholderData: keepPreviousData,
    }),
}
