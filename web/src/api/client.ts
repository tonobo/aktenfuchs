import type * as T from './types'
import { readEventStream } from './sse'

export const BASE = '/api/v1'

const CODES = new Set<string>([
  'bad_request',
  'unauthorized',
  'approval_pending',
  'sign_in_again',
  'forbidden',
  'not_found',
  'conflict',
  'part_of_stack', 'part_without_ai',
  'would_share',
  'too_large',
  'unprocessable',
  'rate_limited',
  'internal',
  'ai_unavailable',
  'ai_not_allowed',
  'ai_cap',
  'ai_cap_total',
  'ai_busy',
  'ai_own_cap',
  'ai_own_off',
  'ai_own_stopped',
  'ai_own_failed',
  'ai_closed',
  'ai_not_usable',
  'unavailable',
  'try_later',
  'unknown_app',
  'app_unreachable',
  'bad_redirect',
  'bad_app_request',
])

/** `offline` (no answer from aktenfuchs, also when only a proxy answers) and `unknown` never come from the server. Translate with `errors:<code>`. */
export class ApiError extends Error {
  readonly status: number
  readonly code: T.ErrorCode | 'offline' | 'unknown'
  readonly fields: Record<string, string>

  constructor(status: number, code: string, message: string, fields: Record<string, string> = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code === 'offline' || CODES.has(code) ? (code as T.ErrorCode | 'offline') : 'unknown'
    this.fields = fields
  }
}

/** Nobody has looked at the request: no connection, or the server has lost its database. */
export const isAway = (err: unknown): boolean => err instanceof ApiError && (err.code === 'offline' || err.code === 'try_later')

/** The session is over: the person has to sign in, or somebody has to let them in, before anything works. */
export const isSignedOut = (err: unknown): boolean => err instanceof ApiError && (err.code === 'unauthorized' || err.code === 'approval_pending')

let onSignedOut: (err: ApiError) => void = () => {}
/** Hears about it from every request, whoever has made it. */
export const handleLostSession = (fn: (err: ApiError) => void) => void (onSignedOut = fn)

/** What went wrong, as a key of the `errors` texts. */
export const errorCode = (err: unknown): string => (err instanceof ApiError ? err.code : 'unknown')

type QueryValue = string | number | boolean | null | undefined | readonly string[]
type Options = { query?: object; body?: unknown; signal?: AbortSignal; accept?: string; timeout?: number }

/** Builds a query string: skips empty values and repeats the key for arrays. */
export function toQuery(query: object | undefined): string {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query ?? {}) as [string, QueryValue][]) {
    if (value === undefined || value === null || value === '') continue
    if (Array.isArray(value)) for (const v of value as readonly string[]) params.append(key, v)
    else params.append(key, String(value))
  }
  const s = params.toString()
  return s ? `?${s}` : ''
}

/** The browser refuses requests that outlive the page above 64 KiB, counted over all that are on their way. */
const KEEPALIVE_CHARS = 4096

/**
 * How long a change that the page shows at once may go without an answer. Then it counts
 * as failed, is taken back and said so, and the changes behind it get their turn.
 */
const ANSWER_MS = 20_000
const MANY_MS = 90_000

async function send(method: string, path: string, opts: Options = {}): Promise<Response> {
  const headers: Record<string, string> = { Accept: opts.accept ?? 'application/json' }
  let body: BodyInit | undefined
  if (opts.body instanceof FormData) body = opts.body
  else if (opts.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(opts.body)
  }
  // The page shows a small change at once, so it must reach the server even if the page is closed right after.
  const keepalive = method !== 'GET' && (body === undefined || (typeof body === 'string' && body.length <= KEEPALIVE_CHARS))
  let res: Response
  try {
    res = await fetch(BASE + path + toQuery(opts.query), { method, headers, body, signal: opts.timeout ? AbortSignal.timeout(opts.timeout) : opts.signal, credentials: 'same-origin', keepalive })
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    throw new ApiError(0, 'offline', 'network request failed')
  }
  if (!res.ok) {
    const err = await toError(res)
    if (isSignedOut(err)) onSignedOut(err)
    throw err
  }
  return res
}

async function toError(res: Response): Promise<ApiError> {
  try {
    const { error } = (await res.json()) as { error: { code: string; message: string; fields?: Record<string, string> } }
    return new ApiError(res.status, error.code, error.message, error.fields)
  } catch {
    const code = res.status === 401 ? 'unauthorized' : res.status === 413 ? 'too_large' : res.status >= 502 ? 'offline' : 'unknown'
    return new ApiError(res.status, code, res.statusText)
  }
}

async function json<R>(method: string, path: string, opts?: Options): Promise<R> {
  const res = await send(method, path, opts)
  // 202: it is on its way, and there is nothing to tell yet.
  if (res.status === 204 || (res.status === 202 && !res.headers.get('Content-Type'))) return undefined as R
  try {
    return (await res.json()) as R
  } catch (err) {
    if (err instanceof DOMException && err.name === 'TimeoutError') throw new ApiError(0, 'offline', 'answer took too long')
    throw err
  }
}

const get = <R>(path: string, query?: object, signal?: AbortSignal) => json<R>('GET', path, { query, signal })
const post = <R>(path: string, body?: unknown) => json<R>('POST', path, { body })
const patch = <R>(path: string, body: unknown) => json<R>('PATCH', path, { body })
const put = <R>(path: string, body: unknown, query?: object) => json<R>('PUT', path, { body, query })
const del = <R = void>(path: string, query?: object) => json<R>('DELETE', path, { query })

/** For changes that the page shows before the answer comes. */
const soon = {
  post: <R>(path: string, body?: unknown, timeout = ANSWER_MS) => json<R>('POST', path, { body, timeout }),
  patch: <R>(path: string, body: unknown, timeout = ANSWER_MS) => json<R>('PATCH', path, { body, timeout }),
  put: <R>(path: string, body: unknown) => json<R>('PUT', path, { body, timeout: ANSWER_MS }),
  del: <R = void>(path: string, query?: object) => json<R>('DELETE', path, { query, timeout: ANSWER_MS }),
}

const e = encodeURIComponent
const own = ({ own, ...query }: T.StatsQuery) => ({ ...query, own: own ? 1 : undefined })

/** `channels`: a way in; `mailboxes`: a sign-in that is none yet. */
export type MailboxRef = { of: 'channels' | 'mailboxes'; id: string }

type Page = { cursor?: string; limit?: number }
type Tenanted = { tenant?: string }

/** URL of a document file, usable in `<img>`, `<iframe>`, pdf.js and download links. */
export function contentUrl(id: string, kind: T.ContentKind, opts: { download?: boolean; version?: number } = {}): string {
  return `${BASE}/documents/${e(id)}/content/${kind}${toQuery({ download: opts.download ? 1 : undefined, v: opts.version })}`
}

/** A file of a listed mail, straight from the mailbox. */
export const mailFileUrl = (channel: string, key: string, n: number) => `${BASE}/channels/${e(channel)}/mails/look/${n}${toQuery({ key })}`

export const loginUrl = (next: string) => `${BASE}/auth/login${toQuery({ next })}`
export const exportVolumeUrl = (id: string, n: number) => `${BASE}/exports/${e(id)}/volumes/${n}`

export type ChatStreamHandlers = {
  onDelta?: (text: string) => void
  onTool?: (tool: { name: string; summary: string }) => void
  onCitations?: (items: T.Citation[]) => void
  onAction?: (action: T.ChatAction) => void
  onDone?: (message: T.ChatMessage) => void
  onError?: (code: string) => void
}

/** Streams an answer. Resolves when the stream ends, rejects with `ApiError` or an abort. */
async function streamAnswer(path: string, body: unknown, on: ChatStreamHandlers, signal?: AbortSignal): Promise<void> {
  const res = await send('POST', path, { body, signal, accept: 'text/event-stream' })
  let finished = false
  try {
    for await (const { event, data } of readEventStream(res)) {
      const d = JSON.parse(data || '{}')
      if (event === 'delta') on.onDelta?.(d.text)
      else if (event === 'tool') on.onTool?.(d)
      else if (event === 'citations') on.onCitations?.(d.items)
      else if (event === 'action') on.onAction?.(d.action)
      else if (event === 'done') {
        finished = true
        on.onDone?.(d.message)
      } else if (event === 'error') {
        finished = true
        on.onError?.(d.code)
      }
    }
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    throw new ApiError(0, 'offline', 'stream interrupted')
  }
  if (!finished) throw new ApiError(0, 'offline', 'stream ended early')
}

export const api = {
  auth: {
    config: () => get<T.AuthConfig>('/auth/config'),
    local: (body: { email: string; password: string }) => post<T.Me>('/auth/local', body),
    logout: () => post<void>('/auth/logout'),
    waiting: (signal?: AbortSignal) => get<T.Waiting>('/auth/waiting', undefined, signal),
  },
  me: {
    get: (signal?: AbortSignal) => get<T.Me>('/me', undefined, signal),
    update: (body: Partial<Pick<T.User, 'name' | 'locale' | 'theme' | 'mascot'>>) => soon.patch<T.Me>('/me', body),
    seenRestore: () => post<void>('/me/restored'),
  },
  tenants: {
    list: () => get<T.List<T.Tenant>>('/tenants'),
    get: (id: string) => get<T.Tenant>(`/tenants/${e(id)}`),
    create: (body: { kind: T.TenantKind; name: string; color: string; adminUserIds?: string[] }) => post<T.Tenant>('/tenants', body),
    /** `aiExisting` with the policy "none": also the documents that are there already. */
    update: (id: string, body: Partial<Pick<T.Tenant, 'name' | 'color' | 'aiPolicyDefault'>> & { aiExisting?: boolean }) => patch<T.Tenant>(`/tenants/${e(id)}`, body),
    remove: (id: string) => del(`/tenants/${e(id)}`),
    addMember: (id: string, body: { userId: string; role: T.Role }) => post<T.Member>(`/tenants/${e(id)}/members`, body),
    updateMember: (id: string, userId: string, body: { role: T.Role }) => patch<T.Member>(`/tenants/${e(id)}/members/${e(userId)}`, body),
    removeMember: (id: string, userId: string) => del(`/tenants/${e(id)}/members/${e(userId)}`),
  },
  invitations: {
    accept: (tenantId: string) => post<void>(`/invitations/${e(tenantId)}/accept`),
    decline: (tenantId: string) => post<void>(`/invitations/${e(tenantId)}/decline`),
  },
  directory: () => get<T.Directory>('/directory'),
  documents: {
    list: (query: T.DocumentFilter & Page = {}, signal?: AbortSignal) => get<T.List<T.Document>>('/documents', query, signal),
    get: (id: string, signal?: AbortSignal) => get<T.DocumentDetail>(`/documents/${e(id)}`, undefined, signal),
    update: (id: string, body: T.DocumentPatch) => soon.patch<T.DocumentDetail>(`/documents/${e(id)}`, body),
    /** Moves to the trash; `permanent` works only from the trash. */
    remove: (id: string, permanent = false) => soon.del(`/documents/${e(id)}`, permanent ? { permanent: 1 } : undefined),
    file: (id: string) => soon.post<T.DocumentDetail>(`/documents/${e(id)}/file`),
    /** Undo of `file`: back to the inbox, the tags it confirmed become suggestions again. */
    unfile: (id: string) => soon.post<T.DocumentDetail>(`/documents/${e(id)}/unfile`),
    restore: (id: string) => soon.post<T.DocumentDetail>(`/documents/${e(id)}/restore`),
    reprocess: (id: string) => soon.post<T.DocumentDetail>(`/documents/${e(id)}/reprocess`),
    unlock: (id: string, body: { password: string; remember: boolean }) => post<T.Unlocked>(`/documents/${e(id)}/unlock`, body),
    /** The mail that a document came with stays behind unless `withMail` is set or nobody new would read it. */
    move: (id: string, tenantId: string, withMail = false) => soon.post<T.DocumentDetail>(`/documents/${e(id)}/move`, { tenantId, withMail }),
    /** With `was`, the facts that the page showed, only the difference is written; 409 names keys that somebody else has changed since. */
    setFacts: (id: string, facts: T.FactInput[], was?: T.FactInput[]) => soon.put<T.DocumentDetail>(`/documents/${e(id)}/facts`, { facts, was }),
    handover: (id: string, tenantId: string, withMail = false) => soon.post<T.Handover>(`/documents/${e(id)}/handover`, { tenantId, withMail }),
    pages: (id: string, ops: T.PageOp[]) => post<T.DocumentDetail>(`/documents/${e(id)}/pages`, { ops }),
    split: (id: string, ranges: [number, number][]) => post<{ ids: string[] }>(`/documents/${e(id)}/split`, { ranges }),
    merge: (ids: string[]) => post<{ ids: string[] }>('/documents/merge', { ids }),
    /** Brings back the documents that this one was joined from. */
    apart: (id: string) => post<{ ids: string[] }>(`/documents/${e(id)}/apart`),
    /** Brings a duplicate back. */
    separate: (id: string) => post<{ id: string }>(`/documents/${e(id)}/separate`),
    bulk: (body: T.BulkRequest) => soon.post<T.BulkResult>('/documents/bulk', body, MANY_MS),
    text: (id: string) => get<{ pages: T.PageText[] }>(`/documents/${e(id)}/text`),
    addLink: (id: string, body: T.LinkInput) => soon.post<T.Link>(`/documents/${e(id)}/links`, body),
    removeLink: (id: string, linkId: string) => soon.del(`/documents/${e(id)}/links/${e(linkId)}`),
    /** Prefer `enqueueUploads` from `@/lib/upload`: it survives a lost connection. */
    upload: (form: FormData) => post<T.UploadResult>('/documents', form),
  },
  stacks: {
    list: () => get<T.Stacks>('/stacks'),
    /** `ids` are all or some of the proposed documents, in any order. */
    join: (id: string, ids: string[]) => post<{ id: string }>(`/stacks/${e(id)}/join`, { ids }),
    /** Takes back `join` of all documents: the question is open again. */
    undo: (id: string) => post<void>(`/stacks/${e(id)}/undo`),
    refuse: (id: string) => post<void>(`/stacks/${e(id)}/refuse`),
  },
  duplicates: {
    list: () => get<{ open: T.DuplicateProposal[] }>('/duplicates'),
    /** `main` is the document that stays in front. */
    merge: (id: string, main: string) => post<{ id: string; copyId: string }>(`/duplicates/${e(id)}/merge`, { main }),
    refuse: (id: string) => post<void>(`/duplicates/${e(id)}/refuse`),
  },
  handovers: {
    list: () => get<T.List<T.Handover>>('/handovers'),
    accept: (id: string) => soon.post<void>(`/handovers/${e(id)}/accept`),
    decline: (id: string) => soon.post<void>(`/handovers/${e(id)}/decline`),
    withdraw: (id: string) => soon.del(`/handovers/${e(id)}`),
  },
  tags: {
    list: (query: Tenanted = {}) => get<T.List<T.Tag>>('/tags', query),
    create: (body: { tenantId: string; name: string; color?: string; parentId?: string | null }) => post<T.Tag>('/tags', body),
    update: (id: string, body: Partial<Pick<T.Tag, 'name' | 'color' | 'parentId'>>) => patch<T.Tag>(`/tags/${e(id)}`, body),
    remove: (id: string) => del(`/tags/${e(id)}`),
    /** 409 `would_share` if people would see more documents by it, unless `share` says that this is fine. */
    merge: (id: string, intoId: string, share = false) => post<void>(`/tags/${e(id)}/merge`, { intoId, share }),
  },
  correspondents: {
    list: (query: Tenanted = {}) => get<T.List<T.Correspondent>>('/correspondents', query),
    create: (body: { tenantId: string; name: string } & Partial<Pick<T.Correspondent, 'aliases' | 'emailDomains' | 'ibans'>>) =>
      post<T.Correspondent>('/correspondents', body),
    update: (id: string, body: Partial<Pick<T.Correspondent, 'name' | 'aliases' | 'emailDomains' | 'ibans'>>) =>
      patch<T.Correspondent>(`/correspondents/${e(id)}`, body),
    remove: (id: string) => del(`/correspondents/${e(id)}`),
    merge: (id: string, intoId: string) => post<void>(`/correspondents/${e(id)}/merge`, { intoId }),
  },
  categories: {
    list: (query: Tenanted = {}) => get<T.List<T.Category>>('/categories', query),
    create: (body: { tenantId: string; name: string; color?: string }) => post<T.Category>('/categories', body),
    update: (id: string, body: Partial<Pick<T.Category, 'name' | 'color'>>) => patch<T.Category>(`/categories/${e(id)}`, body),
    remove: (id: string) => del(`/categories/${e(id)}`),
    merge: (id: string, intoId: string) => post<void>(`/categories/${e(id)}/merge`, { intoId }),
  },
  shares: {
    list: () => get<T.List<T.Share>>('/shares'),
    create: (body: T.ShareInput) => soon.post<T.Share>('/shares', body),
    update: (id: string, body: Pick<T.Share, 'permission'>) => soon.patch<T.Share>(`/shares/${e(id)}`, body),
    remove: (id: string) => soon.del(`/shares/${e(id)}`),
  },
  channels: {
    list: (query: Tenanted = {}) => get<T.List<T.Channel>>('/channels', query),
    create: (body: Omit<T.Channel, 'id' | 'lastOkAt' | 'lastError' | 'problem'> & { login?: string }) => post<T.Channel>('/channels', body),
    update: (id: string, body: Partial<Omit<T.Channel, 'id' | 'tenantId' | 'kind' | 'lastOkAt' | 'lastError' | 'problem'>> & { login?: string; aiExisting?: boolean }) =>
      soon.patch<T.Channel>(`/channels/${e(id)}`, body, MANY_MS), // may change all documents of the channel
    remove: (id: string) => del(`/channels/${e(id)}`),
    test: (id: string) => post<{ ok: boolean; detail: string; problem?: T.ChannelProblem | '' }>(`/channels/${e(id)}/test`),
    scan: (id: string, body: { source: 'platen' | 'adf'; color: boolean; duplex: boolean }) => post<void>(`/channels/${e(id)}/scan`, body),
  },
  /** The list of a mailbox, for whoever signed in to it. */
  channelMails: {
    choices: (id: string) => get<T.MailChoices>(`/channels/${e(id)}/mails/summary`),
    list: (id: string, query: { choice?: string; sender?: string; q?: string } & Page, signal?: AbortSignal) => get<T.List<T.ListedMail>>(`/channels/${e(id)}/mails`, query, signal),
    senders: (id: string, query: { choice: string; q?: string }, signal?: AbortSignal) => get<T.List<T.ListedSender>>(`/channels/${e(id)}/mails/senders`, query, signal),
    look: (id: string, key: string, signal?: AbortSignal) => get<T.MailLook>(`/channels/${e(id)}/mails/look`, { key }, signal),
    decide: (id: string, keys: string[], decision: 'take' | 'leave' | null) => post<void>(`/channels/${e(id)}/mails/decide`, { keys, decision }),
    rule: (id: string, sender: string, action: T.MailRule | null) => post<{ more: number; fewer: number }>(`/channels/${e(id)}/mails/rule`, { sender, action }),
    judge: (id: string, on: boolean, senders = false) => post<void>(`/channels/${e(id)}/mails/judge`, { on, senders }),
    take: (id: string) => post<{ batch: string; mails: number }>(`/channels/${e(id)}/mails/take`),
    undo: (id: string, batch: string) => post<{ documents: number }>(`/channels/${e(id)}/mails/undo`, { batch }),
  },
  /** Folders of a mailbox that is a channel, or of a sign-in that will be one. */
  mailFolders: {
    list: (of: MailboxRef) => get<T.List<T.MailFolder>>(`/${of.of}/${e(of.id)}/folders`),
    create: (of: MailboxRef, name: string) => post<void>(`/${of.of}/${e(of.id)}/folders`, { name }),
  },
  mailboxes: {
    ways: () => get<{ signIn: Partial<Record<T.MailAuth, boolean>>; /** of this instance */ server?: { host: string; name: string } }>('/mailboxes'),
    find: (address: string) => post<T.FoundMailbox>('/mailboxes/find', { address }),
    /** Whether people can sign in at their mail server; empty: no. */
    server: (body: { address?: string } & T.MailServer) => post<{ host: string }>('/mailboxes/server', body),
    login: (body: { provider: T.MailProvider; kind?: 'imap' | 'jmap'; config: T.Channel['config'] }) =>
      post<T.MailboxLogin | { id?: undefined; problem: T.ChannelProblem | ''; detail: string }>('/mailboxes/login', body),
    signIn: (body: { auth: T.MailAuth; address?: string; channelId?: string } & T.MailServer) => post<{ url: string }>('/mailboxes/sign-in', body),
    get: (id: string) => get<T.MailboxLogin>(`/mailboxes/${e(id)}`),
    accounts: (id: string) => get<T.List<T.MailAccount>>(`/mailboxes/${e(id)}/accounts`),
    /** Makes a channel of each, switched off. */
    connect: (id: string, accounts: { id: string; tenantId: string }[]) => post<T.List<T.Channel>>(`/mailboxes/${e(id)}/channels`, { accounts }),
    preview: (id: string, body: { folder: string; sinceDays: number }, signal?: AbortSignal) => json<T.MailPreview>('POST', `/mailboxes/${e(id)}/preview`, { body, signal }),
  },
  pdfPasswords: {
    list: (query: Tenanted = {}) => get<T.List<T.PdfPassword>>('/pdf-passwords', query),
    create: (body: { tenantId: string; label: string; password: string; sender?: string }) => post<T.PdfPassword>('/pdf-passwords', body),
    remove: (id: string) => del(`/pdf-passwords/${e(id)}`),
  },
  search: {
    run: (query: T.SearchQuery & Page, signal?: AbortSignal) => get<T.SearchResult>('/search', query, signal),
    quick: (q: string, signal?: AbortSignal) => get<T.QuickResult>('/search/quick', { q }, signal),
  },
  chats: {
    list: (query: { q?: string } = {}) => get<T.List<T.Chat>>('/chats', query),
    create: (body: { title?: string; tenantScope?: string | null; documentId?: string | null; mode?: T.ChatMode }) => post<T.Chat>('/chats', body),
    get: (id: string) => get<T.ChatDetail>(`/chats/${e(id)}`),
    update: (id: string, body: { title?: string; tenantScope?: string | null; mode?: T.ChatMode }) => soon.patch<T.Chat>(`/chats/${e(id)}`, body),
    remove: (id: string) => del(`/chats/${e(id)}`),
    action: (id: string, actionId: string, confirm: boolean) => post<T.ChatMessage>(`/chats/${e(id)}/actions/${e(actionId)}`, { confirm }),
    undo: (id: string, actionId: string) => post<T.ChatMessage>(`/chats/${e(id)}/actions/${e(actionId)}/undo`),
    /** Sends a message and streams the answer. */
    send: (id: string, content: string, on: ChatStreamHandlers, signal?: AbortSignal) => streamAnswer(`/chats/${e(id)}/messages`, { content }, on, signal),
    /** Replaces the last answer by a new one, streamed like `send`. */
    regenerate: (id: string, on: ChatStreamHandlers, signal?: AbortSignal) => streamAnswer(`/chats/${e(id)}/regenerate`, undefined, on, signal),
  },
  deadlines: {
    list: (query: T.DeadlineQuery = {}) => get<T.List<T.Deadline>>('/deadlines', query),
    create: (body: { documentId: string; date: string; note: string }) => soon.post<T.Deadline>('/deadlines', body),
    /** `date` and `note` only for reminders that people set themselves, and so is `remove`: 409 for all others. */
    update: (id: string, body: { done?: boolean; date?: string; note?: string }) => soon.patch<T.Deadline>(`/deadlines/${e(id)}`, body),
    remove: (id: string) => soon.del(`/deadlines/${e(id)}`),
  },
  calendarToken: {
    get: () => get<T.CalendarToken>('/calendar-token'),
    /** Creates a new address; the old one stops working. */
    renew: () => post<T.CalendarToken>('/calendar-token'),
    enable: () => post<T.CalendarToken>('/calendar-token/enable'),
  },
  stats: (query: T.StatsQuery = {}) => get<T.Stats>('/stats', own(query)),
  statsSpending: (query: T.StatsQuery = {}) => get<T.SpendingStats>('/stats/spending', own(query)),
  statsFiling: (query: T.StatsQuery = {}) => get<T.FilingStats>('/stats/filing', own(query)),
  statsFips: (query: T.StatsQuery = {}) => get<T.FipsStats>('/stats/fips', own(query)),
  statsDocuments: (list: T.StatsList, query: T.StatsQuery = {}) => get<{ items: T.StatsDocument[]; total: number }>('/stats/documents', { ...own(query), list }),
  tips: {
    list: () => get<{ items: T.Tip[] }>('/tips'),
    dismiss: (key: string) => post<void>(`/tips/${e(key)}/dismiss`),
  },
  jobs: {
    list: (query: { state?: T.Job['state'] } = {}) => get<T.List<T.Job>>('/jobs', query),
    retry: (id: string) => post<void>(`/jobs/${e(id)}/retry`),
  },
  push: {
    list: () => get<T.List<{ endpoint: string }>>('/push/subscriptions'),
    subscribe: (sub: PushSubscriptionJSON) => post<void>('/push/subscriptions', sub),
    unsubscribe: (sub: PushSubscriptionJSON) => json<void>('DELETE', '/push/subscriptions', { body: sub }),
  },
  webhooks: {
    list: (query: Tenanted = {}) => get<T.List<T.Webhook>>('/webhooks', query),
    create: (body: { tenantId: string; url: string }) => post<T.WebhookCreated>('/webhooks', body),
    enable: (id: string) => post<T.Webhook>(`/webhooks/${e(id)}/enable`),
    remove: (id: string) => del(`/webhooks/${e(id)}`),
  },
  firefly: {
    get: (tenant: string) => get<T.Firefly>('/integrations/firefly', { tenant }),
    set: (tenant: string, body: T.FireflyInput) => put<T.Firefly>('/integrations/firefly', body, { tenant }),
    suggestions: (query: { tenant?: string; document?: string } = {}) => get<T.List<T.FireflySuggestion>>('/integrations/firefly/suggestions', query),
    accept: (id: string) => soon.post<void>(`/integrations/firefly/suggestions/${e(id)}/accept`),
    dismiss: (id: string) => soon.post<void>(`/integrations/firefly/suggestions/${e(id)}/dismiss`),
  },
  exports: {
    list: () => get<T.List<T.Export>>('/exports'),
    create: (body: T.ExportInput) => post<T.Export>('/exports', body),
  },
  ai: {
    mine: () => get<T.MyAi>('/me/ai'),
    ownModels: (body: T.OwnAiInput) => post<{ items: string[]; problem?: T.AiProblem }>('/me/ai/own/models', body),
    testOwn: (body: T.OwnAiInput) => post<T.AiTest>('/me/ai/own/test', body),
    saveOwn: (body: T.OwnAiInput) => put<T.MyAi>('/me/ai/own', body),
    capOwn: (cap: number | null) => patch<T.MyAi>('/me/ai/own', { cap }),
    removeOwn: () => del<T.MyAi>('/me/ai/own'),
    tenant: (id: string, body: { goes?: 'mine' | 'installation'; others?: boolean }) => patch<T.MyAi>(`/me/ai/tenants/${e(id)}`, body),
    costs: () => get<T.AiCosts>('/admin/ai'),
    limits: (body: Partial<Pick<T.AiCosts, 'newUsersAllowed' | 'ownAllowed' | 'userCap' | 'totalCap'>>) => patch<T.AiCosts>('/admin/ai', body),
    person: (id: string, body: { allowed?: boolean; capMode?: T.AiPerson['capMode']; cap?: number }) => put<T.AiCosts>(`/admin/ai/users/${e(id)}`, body),
  },
  admin: {
    users: () => get<T.List<T.AdminUser>>('/admin/users'),
    createUser: (body: { name: string; email: string; password?: string; isAdmin?: boolean }) => post<T.AdminUser>('/admin/users', body),
    updateUser: (id: string, body: Partial<{ name: string; password: string; isAdmin: boolean; disabled: boolean; waiting: true; aiAllowed: boolean }>) =>
      patch<T.AdminUser>(`/admin/users/${e(id)}`, body),
    status: () => get<T.AdminStatus>('/admin/status'),
    access: () => get<T.AccessSettings>('/admin/access'),
    updateAccess: (body: Pick<T.AccessSettings, 'newAccounts'>) => patch<T.AccessSettings>('/admin/access', body),
    backup: () => get<T.BackupStatus>('/admin/backup'),
    backupReview: () => get<T.BackupReview>('/admin/backup/restored'),
    resumeBackup: () => post<void>('/admin/backup/resume'),
  },
  /**
   * Some of these carry secrets, in what is sent or in the answer. Call those directly and
   * keep what comes back in the state of the component: queries and mutations would cache it.
   */
  backup: {
    /** Secret, both ways. `existingKey` once there are keys. */
    addKeys: (body: { names: string[]; existingKey?: string }) => post<{ keys: T.NewRecoveryKey[] }>('/admin/backup/keys', body),
    /** Secret. */
    confirmKey: (id: string, key: string) => post<void>(`/admin/backup/keys/${e(id)}/confirm`, { key }),
    removeKey: (id: string) => del(`/admin/backup/keys/${e(id)}`),
    /** Forgets keys of a setup that was left; 409 once they are in use. */
    startOver: () => del('/admin/backup/keys'),
    /** Secret. Tests the target, which takes a while. */
    addTarget: (body: T.BackupTargetInput) => post<T.BackupTarget>('/admin/backup/targets', body),
    /** Secret with an access key. */
    updateTarget: (id: string, body: { enabled?: boolean; allowUnlocked?: boolean; cleanupDays?: number; accessKeyId?: string; secretAccessKey?: string }) => patch<void>(`/admin/backup/targets/${e(id)}`, body),
    removeTarget: (id: string) => del(`/admin/backup/targets/${e(id)}`),
    test: (id: string) => post<T.BackupTest>(`/admin/backup/targets/${e(id)}/test`),
    run: (id: string) => post<void>(`/admin/backup/targets/${e(id)}/run`),
    /** Secret, both ways. */
    sheet: (id: string, body: { accessKeyId: string; secretAccessKey: string }) => post<{ place: string }>(`/admin/backup/targets/${e(id)}/sheet`, body),
    snapshots: (id: string) => get<{ items: T.BackupSnapshot[] }>(`/admin/backup/targets/${e(id)}/snapshots`),
    prove: (code: string) => post<void>('/admin/backup/proof', { code }),
  },
  connect: {
    /** `request` is the word in the address of the consent page. */
    request: (request: string) => get<T.ConnectRequest>('/oauth/request', { request }),
    decide: (body: { request: string; allow: boolean; tenants: string[] | null }) => post<T.ConnectRequest>('/oauth/consent', body),
  },
  connectedApps: {
    list: () => get<T.List<T.ConnectedApp>>('/connected-apps'),
    remove: (id: string) => del(`/connected-apps/${e(id)}`),
  },
  apiTokens: {
    list: () => get<T.List<T.ApiToken>>('/api-tokens'),
    /** The token is readable only in this answer. */
    create: (body: { name: string }) => post<T.ApiToken>('/api-tokens', body),
    enable: (id: string) => post<T.ApiToken>(`/api-tokens/${e(id)}/enable`),
    remove: (id: string) => del(`/api-tokens/${e(id)}`),
  },
}
