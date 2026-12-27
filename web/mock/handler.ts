import type * as T from '../src/api/types'
import { mergeFacts } from '../src/components/document/values.ts'
import { backupRoutes, emptyBackup } from './backup.ts'
import { pageText, pdf, renderedHtml, thumbnail, type Sheet } from './files.ts'
import { mailList } from './mails.ts'
import { createDb, FEATURES, isoDay, newId, SMTP, type Db } from './seed.ts'

type Ctx = { req: Request; url: URL; p: Record<string, string>; body: <B>() => Promise<B> }
type Handler = (c: Ctx) => unknown

const MAIL_HOSTS: { provider: T.MailProvider; host: string; domains: RegExp }[] = [
  { provider: 'gmail', host: 'imap.gmail.com', domains: /^(gmail|googlemail)\.com$/ },
  { provider: 'outlook', host: 'outlook.office365.com', domains: /^(outlook|hotmail|live)\./ },
  { provider: 'icloud', host: 'imap.mail.me.com', domains: /^(icloud|me|mac)\.com$/ },
  { provider: 'gmx', host: 'imap.gmx.net', domains: /^gmx\./ },
  { provider: 'webde', host: 'imap.web.de', domains: /^web\.de$/ },
  { provider: 'tonline', host: 'secureimap.t-online.de', domains: /^t-online\.de$/ },
]
const FOLDERS: T.MailFolder[] = [
  { name: 'INBOX', mails: 4812, role: 'inbox' },
  { name: 'Belege', mails: 164 },
  { name: 'Reisen/Italien', mails: 38 },
  { name: 'Schule', mails: 91 },
  { name: 'Papierkorb', mails: 27, role: 'trash' },
]

export class Fail extends Error {
  constructor(
    readonly status: number,
    readonly code: T.ErrorCode,
    readonly fields?: Record<string, string>,
  ) {
    super(code)
  }
}

function connectRequest(request: string): T.ConnectRequest {
  if (request === 'claude') return { app: { name: 'Claude', host: 'claude.ai', device: false, describedAt: 'claude.ai' } }
  if (request === 'code') return { app: { name: 'Claude Code', host: 'localhost', device: true, describedAt: 'claude.ai' } }
  if (request === 'stranger') return { app: { name: 'Claude', host: 'claude-login.example', device: false } }
  if (request === 'broken') return { redirect: 'https://app.example/callback?error=invalid_request' }
  if (request === 'redirect') throw new Fail(400, 'bad_redirect')
  throw new Fail(400, request ? 'unknown_app' : 'bad_app_request')
}

export type MockOptions = { latency?: number; stepMs?: number }

/** In-memory backend for the contract in docs/api.md. One instance holds one state. */
export function createMock(options: MockOptions = {}) {
  const latency = options.latency ?? 120
  const stepMs = options.stepMs ?? 1400
  let db: Db = createDb()
  const listeners = new Set<(event: string, data: unknown) => void>()
  const timers = new Set<ReturnType<typeof setTimeout>>()
  /** What the last filing of a document confirmed, for its undo. */
  const filings = new Map<string, { confirmed: T.Tag[]; suggestions: T.Suggestion[] }>()

  /** Pages of documents that were rotated or shortened. */
  const sheets = new Map<string, Sheet[]>()

  const later = (ms: number, fn: () => void) => {
    const t = setTimeout(() => {
      timers.delete(t)
      fn()
    }, ms)
    timers.add(t)
  }
  /** Answers a server gives for addresses it will not call. */
  const checkAddress = (field: string, value: string) => {
    let u: URL
    try {
      u = new URL(value)
    } catch {
      throw new Fail(422, 'unprocessable', { [field]: 'invalid' })
    }
    if (u.protocol !== 'https:') throw new Fail(422, 'unprocessable', { [field]: 'https_required' })
    if (/^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(u.hostname)) throw new Fail(422, 'unprocessable', { [field]: 'private_address' })
    if (u.port && u.port !== '8443') throw new Fail(422, 'unprocessable', { [field]: 'port_not_allowed' })
    return u
  }
  const publish = (event: string, data: unknown) => listeners.forEach((l) => l(event, data))
  const inboxCount = () => db.documents.filter((d) => d.status === 'inbox' && d.access.owner).length
  const publishDoc = (d: T.Document) => {
    publish('document', { id: d.id, status: d.status, step: d.processing?.step ?? null })
    publish('inbox', { count: inboxCount() })
  }
  let receivesMail = true
  const me = (): T.Me => ({ user: db.user, tenants: db.tenants.map(({ members: _m, ...x }) => x), inboxCount: inboxCount(), waitingAccounts: db.adminUsers.filter((u) => u.waitingSince).length, signIn: null, invitations: db.invitations, restoredTo: db.restoredTo, restoredOff: db.restoredTo ? ['calendar', 'webhooks'] : [], features: { ...FEATURES, mail: receivesMail } })
  const by = <X extends { id: string }>(items: X[], id: string | undefined): X => {
    const x = items.find((i) => i.id === id)
    if (!x) throw new Fail(404, 'not_found')
    return x
  }
  const drop = <X extends { id: string }>(items: X[], id: string | undefined) => {
    by(items, id)
    items.splice(items.findIndex((i) => i.id === id), 1)
  }
  const lists = new Map<string, ReturnType<typeof mailList>>()
  const mailsOf = (id: string | undefined) => {
    const c = by(db.channels, id)
    if (!c.config.choose) throw new Fail(409, 'conflict')
    let l = lists.get(c.id)
    if (!l) lists.set(c.id, (l = mailList()))
    return l
  }
  const list = <X>(items: X[]): T.List<X> => ({ items, nextCursor: null, total: items.length })
  const log = (d: T.DocumentDetail, action: string, detail: Record<string, unknown> = {}) =>
    d.history.unshift({ at: new Date().toISOString(), actor: db.user.name, action, detail })
  const tenantName = (id: string) =>
    db.tenants.find((t) => t.id === id)?.name ?? db.directory.tenants.find((t) => t.id === id)?.name ?? ''
  const money = (d: T.Document) => Number(d.facts.find((f) => f.key === 'gross')?.value ?? Number.NaN)

  const editable = (id: string | undefined) => {
    const d = by(db.documents, id)
    if (!d.access.canEdit) throw new Fail(403, 'forbidden')
    return d
  }
  const owned = (id: string | undefined) => {
    const d = by(db.documents, id)
    if (!d.access.owner) throw new Fail(403, 'forbidden')
    return d
  }

  function filterDocs(q: URLSearchParams): T.DocumentDetail[] {
    const tags = q.getAll('tag')
    const amountMin = q.get('amountMin')
    const amountMax = q.get('amountMax')
    const status = q.get('status')
    // A sender or category stands for the ones of the same name that other owners have.
    const sameName = (list: { id: string; name: string }[], id: string | null) => {
      const name = list.find((x) => x.id === id)?.name.toLowerCase()
      return (x: { id: string | null; name: string } | null) => x !== null && (x.id === id || x.name.toLowerCase() === name)
    }
    const isCorrespondent = sameName(db.correspondents, q.get('correspondent'))
    const isCategory = sameName(db.categories, q.get('category'))
    return db.documents.filter(
      (d) =>
        (status ? d.status === status || (status === 'inbox' && d.status === 'processing') : d.status !== 'trashed' && d.status !== 'part') &&
        (!q.get('tenant') || d.tenantId === q.get('tenant')) &&
        tags.every((t) => d.tags.some((x) => x.id === t)) &&
        (!q.get('correspondent') || isCorrespondent(d.correspondent)) &&
        (!q.get('category') || isCategory(d.category)) &&
        (!q.get('from') || (d.docDate ?? '') >= (q.get('from') ?? '')) &&
        (!q.get('to') || (d.docDate !== null && d.docDate <= (q.get('to') ?? ''))) &&
        (!amountMin || money(d) >= Number(amountMin)) &&
        (!amountMax || money(d) <= Number(amountMax)) &&
        (!q.get('mime') || d.mime.startsWith(q.get('mime') ?? '')) &&
        (q.get('shared') !== 'with_me' || !d.access.owner) &&
        (q.get('shared') !== 'by_me' || (d.access.owner && d.access.sharedVia.length > 0)) &&
        (q.get('ai') !== 'none' || d.aiPolicy === 'none') &&
        (!q.get('source') || d.source.kind === q.get('source')) &&
        (q.get('own') !== '1' || d.access.owner),
    )
  }

  function sortDocs(docs: T.DocumentDetail[], q: URLSearchParams) {
    const dir = (q.get('dir') ?? (q.get('sort') === 'title' ? 'asc' : 'desc')) === 'asc' ? 1 : -1
    const value = (d: T.Document): string | number =>
      q.get('sort') === 'title' ? d.title.toLowerCase() : q.get('sort') === 'date' ? (d.docDate ?? '') : q.get('sort') === 'amount' ? money(d) || 0 : d.addedAt
    return [...docs].sort((a, b) => {
      const x = value(a)
      const y = value(b)
      return (typeof x === 'number' ? x - Number(y) : x.localeCompare(String(y), 'de')) * dir
    })
  }

  function page<X>(items: X[], q: URLSearchParams): T.List<X> {
    const limit = Math.min(200, Number(q.get('limit') ?? 50))
    const start = Number(q.get('cursor') ?? 0)
    const end = start + limit
    return { items: items.slice(start, end), nextCursor: end < items.length ? String(end) : null, total: items.length }
  }

  function fileDoc(d: T.DocumentDetail) {
    filings.set(d.id, { confirmed: d.suggestedTags, suggestions: d.suggestions })
    d.tags = [...d.tags, ...d.suggestedTags.filter((s) => !d.tags.some((t) => t.id === s.id))]
    d.suggestedTags = []
    d.suggestions = []
    d.status = 'filed'
    log(d, 'filed')
    publishDoc(d)
  }
  function unfileDoc(d: T.DocumentDetail) {
    if (d.status !== 'filed') throw new Fail(409, 'conflict')
    const { confirmed, suggestions } = filings.get(d.id) ?? { confirmed: [], suggestions: [] }
    d.tags = d.tags.filter((t) => !confirmed.some((s) => s.id === t.id))
    d.suggestedTags = confirmed
    d.suggestions = suggestions
    d.status = 'inbox'
    log(d, 'unfiled')
    publishDoc(d)
  }
  /** What the parts of stacks were before. */
  const behind = new Map<string, T.DocStatus>()
  const accepted = new Map<string, { found: T.StackProposal; whole: string }>()
  const apart = (id: string) => {
    const whole = owned(id)
    if (!whole.madeOf.length) throw new Fail(409, 'conflict')
    const ids = whole.madeOf.map((x) => x.id)
    for (const d of db.documents.filter((x) => ids.includes(x.id))) {
      Object.assign(d, { status: behind.get(d.id) ?? 'inbox', partOf: null })
      publishDoc(d)
    }
    whole.madeOf = []
    trash(whole)
    return { ids }
  }
  const separate = (id: string) => {
    const copy = owned(id)
    const main = db.documents.find((d) => d.id === copy.duplicateOf)
    if (!main) throw new Fail(409, 'conflict')
    Object.assign(copy, { status: behind.get(id) ?? 'inbox', partOf: null, duplicateOf: undefined })
    main.duplicates = main.duplicates.filter((d) => d.id !== id)
    const found = merged.get(id)
    if (found) db.duplicates.push(found)
    publishDoc(copy)
    publishDoc(main)
    return { id: main.id }
  }
  const merged = new Map<string, T.DuplicateProposal>()
  const join = (ids: string[]) => {
    const docs = ids.map((id) => editable(id))
    const [first] = docs
    if (!first || docs.length < 2) throw new Fail(422, 'unprocessable', { ids: 'too_few' })
    if (docs.some((d) => d.status === 'part')) throw new Fail(409, 'part_of_stack')
    const part = (d: T.DocumentDetail) => ({ id: d.id, title: d.title, pageCount: d.pageCount })
    const whole = ingest(first.title, first.tenantId, { pageCount: docs.reduce((n, d) => n + d.pageCount, 0), madeOf: docs.map(part) })
    for (const d of docs) {
      behind.set(d.id, d.status)
      Object.assign(d, { status: 'part', partOf: part(whole) })
      publishDoc(d)
    }
    return whole.id
  }
  function trash(d: T.DocumentDetail) {
    d.status = 'trashed'
    log(d, 'trashed')
    publishDoc(d)
  }
  function moveDoc(d: T.DocumentDetail, tenantId: string, withMail = false) {
    const members = (id: string) => db.tenants.find((t) => t.id === id)?.members?.map((m) => m.userId) ?? []
    if (!withMail && members(tenantId).some((id) => !members(d.tenantId).includes(id))) {
      d.source = { kind: d.source.kind }
      d.links = d.links.filter((l) => l.kind !== 'mail')
    }
    by(db.tenants.filter((t) => t.kind !== 'virtual'), tenantId)
    log(d, 'moved', { from: d.tenantName, to: tenantName(tenantId) })
    db.shares = db.shares.filter((s) => !(s.subject === 'document' && s.subjectId === d.id))
    Object.assign(d, { tenantId, tenantName: tenantName(tenantId), shares: [], suggestions: d.suggestions.filter((s) => s.kind !== 'owner') })
    d.access.sharedVia = []
    publishDoc(d)
  }
  function addShare(input: T.ShareInput): T.Share {
    const target = db.directory.tenants.find((t) => t.id === input.targetTenantId)
    if (!target) throw new Fail(422, 'unprocessable', { targetTenantId: 'invalid' })
    const subject =
      input.subject === 'document' ? owned(input.subjectId) : input.subject === 'tag' ? by(db.tags, input.subjectId) : by(db.channels, input.subjectId)
    const s: T.Share = {
      ...input, id: newId(), subjectName: 'title' in subject ? subject.title : subject.name, ownerTenantId: subject.tenantId,
      targetName: target.name, targetKind: target.kind, createdAt: new Date().toISOString(),
    }
    db.shares.push(s)
    const via = { shareId: s.id, targetTenantId: s.targetTenantId, targetName: s.targetName }
    for (const d of db.documents) {
      const hit = s.subject === 'document' ? d.id === s.subjectId : s.subject === 'tag' ? d.tags.some((t) => t.id === s.subjectId) : d.source.channelId === s.subjectId
      if (!hit) continue
      d.access.sharedVia.push(via)
      if (s.subject === 'document') {
        d.shares.push(s)
        d.suggestions = d.suggestions.filter((x) => !(x.kind === 'share' && x.tenantId === s.targetTenantId))
        log(d, 'shared', { with: s.targetName })
      }
    }
    if (s.subject !== 'document') publish('membership', {})
    return s
  }

  function ingest(title: string, tenantId: string, more: Partial<T.DocumentDetail>): T.DocumentDetail {
    const template = db.documents[0]
    if (!template) throw new Fail(500, 'internal')
    const id = newId()
    const d: T.DocumentDetail = {
      ...structuredClone(template), id, tenantId, tenantName: tenantName(tenantId), title, docDate: null, addedAt: new Date().toISOString(),
      status: 'processing', aiPolicy: 'standard', correspondent: null, category: null, tags: [], suggestedTags: [], facts: [], suggestions: [], shares: [], links: [], madeOf: [], partOf: null, duplicates: [],
      hasEInvoice: false, missingAttachment: false, pageCount: 1, source: { kind: 'upload' }, access: { owner: true, canEdit: true, sharedVia: [] },
      processing: { step: 'ocr' }, history: [{ at: new Date().toISOString(), actor: db.user.name, action: 'created', detail: {} }], ...more,
    }
    db.documents.unshift(d)
    db.letters.set(id, { accent: '#d9571c', body: ['Dieses Dokument wurde gerade hochgeladen.'] })
    publishDoc(d)
    process(d)
    return d
  }
  function process(d: T.DocumentDetail) {
    for (const [i, step] of ['ocr', 'classify', 'embed'].entries()) {
      later(stepMs * i, () => {
        d.status = 'processing'
        d.processing = { step }
        publishDoc(d)
      })
    }
    later(stepMs * 3, () => {
      d.status = 'inbox'
      delete d.processing
      d.docDate ??= isoDay(-3)
      d.lang ??= 'de'
      publishDoc(d)
    })
  }

  const textOf = (d: T.Document) => {
    const letter = db.letters.get(d.id) ?? { accent: '#d9571c', body: [] }
    return Array.from({ length: Math.min(d.pageCount, 30) }, (_, i) => ({ n: i + 1, text: pageText(d, letter, i + 1), source: d.source.kind === 'camera' || d.source.kind === 'escl' ? 'ocr' : 'text' }))
  }

  function search(q: URLSearchParams): T.SearchResult {
    const query = (q.get('q') ?? '').trim()
    const phrases = [...query.matchAll(/"([^"]+)"/g)].map((m) => m[1] ?? '')
    const ownPeriod = q.get('from') !== null || q.get('to') !== null
    const period = ownPeriod || q.get('noPeriod') === '1' ? null : /\b(20\d\d|letztes Jahr|last year)\b/i.exec(query.replace(/"[^"]*"/g, ' '))
    const periodText = period?.[1]
    const year = periodText && (/^\d/.test(periodText) ? periodText : String(new Date().getFullYear() - 1))
    const interpreted = { ...(year ? { from: `${year}-01-01`, to: `${year}-12-31`, periodText } : {}), phrases }
    const terms = (periodText ? query.replace(periodText, ' ') : query).replace(/["?]/g, ' ').toLowerCase().split(/\s+/).filter((w) => w.length > 1)
    const hits = filterDocs(q).flatMap((d): T.SearchHit[] => {
      if (year && !d.docDate?.startsWith(year)) return []
      const pages = textOf(d)
      const hay = [d.title, d.correspondent?.name, d.category?.name, ...d.tags.map((t) => t.name), ...d.facts.map((f) => f.value.replace('.', ','))].join(' ').toLowerCase()
      const found = terms.filter((t) => hay.includes(t) || pages.some((p) => p.text.toLowerCase().includes(t)))
      if (terms.length && !found.length) return []
      const snippets = pages
        .flatMap((p) => p.text.split('\n').filter((l) => found.some((t) => l.toLowerCase().includes(t))).slice(0, 2).map((l) => ({ page: p.n, html: mark(l, found) })))
        .slice(0, 3)
      const exact = found.some((t) => /\d/.test(t)) || phrases.some((p) => hay.includes(p.toLowerCase()))
      return [{ document: summary(d), snippets, score: found.length + (terms.some((t) => d.title.toLowerCase().includes(t)) ? 1 : 0), matched: exact ? ['exact', 'text'] : snippets.length ? ['text', 'vector'] : ['vector'] }]
    })
    hits.sort((a, b) => b.score - a.score)
    return { ...page(hits.slice(0, 500), q), total: hits.length, interpreted, degraded: false, degradedReason: null }
  }

  function stats(q: URLSearchParams): T.Stats {
    const from = q.get('from') ?? isoDay(-365)
    const to = q.get('to') ?? isoDay(0)
    const own = q.get('own') === 'true' || q.get('own') === '1'
    const docs = db.documents.filter((d) => d.status !== 'trashed' && d.status !== 'part' && (d.docDate ?? '') >= from && (d.docDate ?? '') <= to && (!q.get('tenant') || d.tenantId === q.get('tenant')) && (!own || d.access.owner))
    const bills = docs.filter((d) => !Number.isNaN(money(d)))
    const months: string[] = []
    for (let c = new Date(from.slice(0, 7) + '-15'); c.toISOString().slice(0, 7) <= to.slice(0, 7); c.setMonth(c.getMonth() + 1)) months.push(c.toISOString().slice(0, 7))
    const sum = (key: (d: T.Document) => string) => {
      const m = new Map<string, number>()
      for (const d of bills) m.set(key(d), (m.get(key(d)) ?? 0) + money(d))
      return [...m].sort((a, b) => b[1] - a[1])
    }
    /** Null if several owners have an entry of this kind, or none. */
    const only = (ids: (string | null | undefined)[]) => {
      const known = new Set(ids)
      return known.size === 1 ? ([...known][0] ?? null) : null
    }
    const perMonth = new Map(sum((d) => d.docDate?.slice(0, 7) ?? ''))
    return {
      documentsPerMonth: months.map((month) => ({ month, count: docs.filter((d) => d.docDate?.startsWith(month)).length })),
      spendByCategory: sum((d) => d.category?.key ?? '').map(([key, total]) => ({ id: only(bills.filter((d) => (d.category?.key ?? '') === key).map((d) => d.category?.id)), key: key || null, categoryName: key ? (db.categories.find((c) => c.key === key)?.name ?? key) : '–', total: total.toFixed(2), currency: 'EUR' })),
      spendByCorrespondent: sum((d) => d.correspondent?.name ?? '–').map(([name, total]) => ({ id: only(bills.filter((d) => d.correspondent?.name === name).map((d) => d.correspondent?.id)), name, total: total.toFixed(2), currency: 'EUR' })),
      spendPerMonth: months.map((month) => ({ month, total: (perMonth.get(month) ?? 0).toFixed(2), currency: 'EUR' })),
      bySource: [...Map.groupBy(docs, (d) => d.source.kind)].map(([kind, x]) => ({ kind, count: x.length })).sort((a, b) => b.count - a.count),
      processing: { queued: db.jobs.filter((j) => j.state === 'queued' || j.state === 'running').length, dead: db.jobs.filter((j) => j.state === 'dead').length },
      ai: months.slice(-3).flatMap((month, i) => [
        { month, provider: 'hetzner', model: 'zai-org/GLM-5.3', tokens: 210_000 + i * 48_000, pages: 0, cost: (0.41 + i * 0.12).toFixed(2) },
        { month, provider: 'hetzner', model: 'zai-org/GLM-5.3-Flash', tokens: 640_000 + i * 90_000, pages: 0, cost: (0.22 + i * 0.05).toFixed(2) },
        { month, provider: 'mistral', model: 'mistral-ocr-latest', tokens: 0, pages: 61 + i * 17, cost: (0.06 + i * 0.02).toFixed(2) },
      ]),
    }
  }

  const yearBefore = (day: string) => `${Number(day.slice(0, 4)) - 1}${day.slice(4) === '-02-29' ? '-02-28' : day.slice(4)}`
  function statsSpending(q: URLSearchParams): T.SpendingStats {
    const from = q.get('from') ?? isoDay(-365)
    const to = [q.get('to') ?? isoDay(0), isoDay(0)].sort()[0] ?? ''
    const span = (a: string, b: string) => {
      const p = new URLSearchParams(q)
      p.set('from', a)
      p.set('to', b)
      return stats(p)
    }
    const compared = from <= to && yearBefore(to) < from ? { from, to, beforeFrom: yearBefore(from), beforeTo: yearBefore(to) } : null
    const all = span(isoDay(-790), isoDay(0))
    const bills = filterDocs(new URLSearchParams([...q].filter(([k]) => k === 'tenant' || k === 'own'))).filter((d) => d.docDate && !Number.isNaN(money(d)))
    const recurring = all.spendByCorrespondent.flatMap((s): T.RecurringCost[] => {
      const own = bills.filter((d) => d.correspondent?.name === s.name).sort((a, b) => (a.docDate ?? '').localeCompare(b.docDate ?? ''))
      const [first, last] = [own[0], own.at(-1)]
      if (!first?.docDate || !last?.docDate || own.length < 3) return []
      const gap = (Date.parse(last.docDate) - Date.parse(first.docDate)) / 86_400_000 / (own.length - 1)
      const [every, times] = gap < 40 ? (['month', 12] as const) : gap < 110 ? (['quarter', 4] as const) : (['year', 1] as const)
      const changed = own.findLastIndex((d) => money(d) !== money(last))
      const before = own[changed]
      const varies = new Set(own.slice(-4).map(money)).size > 2
      return [{
        correspondentId: last.correspondent?.id ?? null, name: s.name, categoryName: last.category?.name, categoryKey: last.category?.key ?? null, every,
        amount: money(last).toFixed(2), currency: 'EUR', perYear: (money(last) * times).toFixed(2), varies, first: first.docDate, last: last.docDate, count: own.length,
        ...(before && !varies ? { before: money(before).toFixed(2), since: own[changed + 1]?.docDate ?? null } : { since: null }),
      }]
    }).sort((a, b) => Number(b.perYear) - Number(a.perYear))
    if (!compared) return { compared, totals: [], months: [], categories: [], correspondents: [], recurring }
    const now = span(from, to)
    const then = span(compared.beforeFrom, compared.beforeTo)
    const join = <X extends { total: string; currency: string }>(a: X[], b: X[], key: (x: X) => string, name: (x: X) => string): T.SpendChange[] => {
      const rows = new Map<string, T.SpendChange>()
      const row = (x: X) => {
        const r = rows.get(key(x)) ?? { id: null, name: name(x), key: null, ...x, total: '0.00', before: '0.00' }
        rows.set(key(x), r)
        return r
      }
      a.forEach((x) => (row(x).total = x.total))
      b.forEach((x) => (row(x).before = x.total))
      return [...rows.values()]
    }
    const total = (x: T.Stats) => x.spendPerMonth.reduce((n, m) => n + Number(m.total), 0).toFixed(2)
    const count = (a: string, b: string) => bills.filter((d) => (d.docDate ?? '') >= a && (d.docDate ?? '') <= b).length
    return {
      compared,
      totals: [{ currency: 'EUR', total: total(now), before: total(then), count: count(from, to), beforeCount: count(compared.beforeFrom, compared.beforeTo) }],
      months: join(now.spendPerMonth, then.spendPerMonth.map((m) => ({ ...m, month: `${Number(m.month.slice(0, 4)) + 1}${m.month.slice(4)}` })), (m) => m.month, (m) => m.month),
      categories: join(now.spendByCategory, then.spendByCategory, (c) => c.key ?? c.categoryName, (c) => c.categoryName),
      correspondents: join(now.spendByCorrespondent, then.spendByCorrespondent, (c) => c.name, (c) => c.name),
      recurring,
    }
  }

  /** The lists decide, so that every number fits what is behind it. */
  function statsLists(q: URLSearchParams): Record<T.StatsList, T.StatsDocument[]> {
    const within = (day: string | null | undefined) => !!day && day >= (q.get('from') ?? '') && day <= (q.get('to') ?? '9')
    const row = (d: T.Document, date: string): T.StatsDocument => ({ id: d.id, title: d.title, tenantId: d.tenantId, date, size: d.size })
    const own = db.documents.filter((d) => d.access.owner && d.status !== 'trashed' && d.status !== 'part' && (!q.get('tenant') || d.tenantId === q.get('tenant')))
    const filed = own.filter((d) => d.status === 'filed' && within(d.addedAt.slice(0, 10)))
    const over = db.deadlines.filter((l) => l.kind !== 'warranty' && !l.done && l.date < isoDay(0) && within(l.date) && (!q.get('tenant') || l.tenantId === q.get('tenant')))
    const cited = new Set(db.chats.flatMap((c) => c.messages).flatMap((m) => m.citations.map((x) => x.documentId)))
    return {
      filed: filed.map((d) => row(d, d.addedAt.slice(0, 10))),
      corrected: filed.filter((_, i) => i % 9 === 4).map((d) => row(d, d.addedAt.slice(0, 10))),
      late: filed.slice(3, 4).map((d) => row(d, d.docDate ?? isoDay(-30))),
      open: over.flatMap((l) => db.documents.filter((d) => d.id === l.documentId).map((d) => row(d, l.date))),
      read: db.documents.filter((d) => cited.has(d.id)).map((d) => row(d, d.docDate ?? d.addedAt.slice(0, 10))),
      largest: [...own].sort((a, b) => b.size - a.size).map((d) => row(d, d.docDate ?? d.addedAt.slice(0, 10))),
    }
  }
  function statsFiling(q: URLSearchParams): T.FilingStats {
    const lists = statsLists(q)
    const inbox = db.documents.filter((d) => d.access.owner && d.status === 'inbox' && (!q.get('tenant') || d.tenantId === q.get('tenant')))
    const shares = new URLSearchParams([...q].filter(([k]) => k === 'tenant' || k === 'own'))
    shares.set('shared', 'by_me')
    const byMe = filterDocs(shares)
    shares.set('shared', 'with_me')
    const count = (rows: { tenantId: string; name: string }[]) => [...Map.groupBy(rows, (r) => r.tenantId)].map(([tenantId, x]) => ({ tenantId, name: x[0]?.name ?? '', count: x.length })).sort((a, b) => b.count - a.count)
    return {
      filed: lists.filed.length, waitSeconds: lists.filed.length ? 19 * 3600 : 0, recognized: Math.max(0, lists.filed.length - 2), corrected: lists.corrected.length,
      deadlinesMet: db.deadlines.filter((l) => l.done).length + 6, deadlinesLate: lists.late.length, deadlinesOpen: lists.open.length,
      inbox: inbox.length, oldestInbox: inbox.map((d) => d.addedAt).sort()[0] ?? null,
      sharedWithMe: count(filterDocs(shares).map((d) => ({ tenantId: d.tenantId, name: d.tenantName }))),
      sharedByMe: byMe.length, sharedTo: count(byMe.flatMap((d) => d.access.sharedVia.map((v) => ({ tenantId: v.targetTenantId, name: v.targetName })))),
      storage: [...Map.groupBy(lists.largest, (d) => d.tenantId)].map(([tenantId, x]) => ({ tenantId, bytes: x.reduce((n, d) => n + d.size, 0) })).sort((a, b) => b.bytes - a.bytes),
    }
  }
  function statsFips(q: URLSearchParams): T.FipsStats {
    const asked = db.chats.map((c) => c.messages.filter((m) => m.role === 'user' && m.createdAt.slice(0, 10) >= (q.get('from') ?? '') && m.createdAt.slice(0, 10) <= (q.get('to') ?? '9')).length).filter(Boolean)
    const questions = asked.reduce((n, x) => n + x, 0)
    return { questions, chats: asked.length, documents: questions ? statsLists(q).read.length : 0, cost: (questions * 0.0123).toFixed(4) }
  }

  function events(signal: AbortSignal): Response {
    return stream(signal, (send) => {
      send('ping', {})
      const ping = setInterval(() => send('ping', {}), 25_000)
      listeners.add(send)
      return () => {
        clearInterval(ping)
        listeners.delete(send)
      }
    })
  }

  function aiCosts(): T.AiCosts {
    const sum = (k: keyof T.AiSpent) => db.ai.items.reduce((n, p) => n + p.spent[k], 0)
    const now = new Date()
    const first = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-01`
    return { ...db.ai, month: first(now), resumes: first(new Date(now.getFullYear(), now.getMonth() + 1, 1)), spent: { chat: sum('chat'), documents: sum('documents'), search: sum('search'), total: sum('total') } }
  }

  const ownAi: { own: T.OwnAi | null; tenants: Map<string, Partial<T.AiTenant>> } = { own: null, tenants: new Map() }
  function myAi(): T.MyAi {
    const me = db.ai.items.find((p) => p.userId === db.user.id)
    if (!me) throw new Fail(404, 'not_found')
    const { spent, cap, allowed, waiting } = me
    const { month, resumes, spent: all } = aiCosts()
    const refusal = !allowed ? 'not_allowed' : cap !== null && spent.total >= cap ? 'cap' : db.ai.totalCap !== null && all.total >= db.ai.totalCap ? 'cap_total' : null
    const managed = db.tenants.filter((t) => t.kind !== 'virtual' && t.role === 'admin')
    const own = ownAi.own && { ...ownAi.own, refusal: !db.ai.ownAllowed ? 'own_off' as const : ownAi.own.cap !== null && ownAi.own.spent.total >= ownAi.own.cap ? 'own_cap' as const : null }
    return {
      enabled: true, allowed, cap, spent, refusal, waiting, paysFor: managed.map((t) => t.name), admins: db.adminUsers.filter((u) => u.isAdmin).map((u) => u.name), priced: true, eurPerUsd: db.ai.eurPerUsd, month, resumes,
      ownAllowed: db.ai.ownAllowed, own,
      tenants: managed.map((t) => {
        const set = ownAi.tenants.get(t.id)
        const goes = own && t.id === db.user.personalTenantId ? 'mine' : (set?.goes ?? 'installation')
        return {
          owner: db.user.name, others: false, setBy: '', setByMe: false, setAt: null, kind: goes === 'mine' && own ? own.kind : '', baseUrl: goes === 'mine' && own ? own.baseUrl : '',
          ...set, id: t.id, name: t.name, person: t.id === db.user.personalTenantId, goes,
        }
      }),
    }
  }
  /** Addresses with "simple" lack the model for vectors, the key "wrong" is refused. */
  function tryAi(b: T.OwnAiInput): T.AiTest {
    if (!b.key && !ownAi.own) throw new Fail(422, 'unprocessable', { key: 'required' })
    if (b.kind === 'other' && !b.baseUrl?.startsWith('https://')) throw new Fail(422, 'unprocessable', { baseUrl: 'https_required' })
    if (b.key === 'wrong') return { usable: false, items: [{ what: 'chat', ok: false, problem: 'key' }] }
    const items: T.AiTest['items'] = [{ what: 'chat', ok: true }, { what: 'tools', ok: true }, { what: 'structured', ok: true }, b.baseUrl?.includes('simple') ? { what: 'meaning', ok: false, problem: 'missing' } : { what: 'meaning', ok: true }]
    return { usable: true, items: b.scanKey ? [...items, { what: 'scans', ok: true }] : items }
  }

  type Planned = T.ChatAction & { reach: 'edit' | 'wide' | 'ask' }
  /** What a question asks to change, by its words. */
  function planned(chat: T.ChatDetail, question: string, docs: T.Document[]): Planned[] {
    const own = docs.filter((d) => d.access.owner)
    const [doc] = own
    if (!doc) return []
    const plan = (reach: Planned['reach'], kind: string, op: string, summary: string, on = [doc]): Planned => ({
      reach, id: newId(), kind, op, summary, state: 'open', documents: on.map(({ id, title }) => ({ id, title })), count: on.length, failed: [], canUndo: false, ask: reach === 'ask',
    })
    const names = own.map((d) => `„${d.title}“`).join(', ')
    const tag = db.tags.find((t) => t.tenantId === doc.tenantId)
    return [
      ...(/erinner|remind/i.test(question) ? [plan('edit', 'set_reminder', 'create', `Erinnerung am ${isoDay(7).split('-').reverse().join('.')} für „${doc.title}“`)] : []),
      ...(/markier|\btag\b/i.test(question) && tag ? [plan('edit', 'change_documents', 'tag', `Tag „${tag.name}“ kommt an ${names}.`, own)] : []),
      ...(/papierkorb|trash/i.test(question) ? own.map((d) => plan('wide', 'remove_documents', 'trash', `„${d.title}“ kommt in den Papierkorb.`, [d])) : []),
      ...(/\bteile?\b|\bshare\b/i.test(question) && !chat.documentId ? [plan('ask', 'share_documents', 'share', `Jannis Winterfeld sieht dann „${doc.title}“.`)] : []),
    ]
  }
  const undos = new Map<string, () => void>()
  /** Does what the action says, so that the pages show it as well. */
  function carryOut(a: T.ChatAction) {
    const docs = db.documents.filter((d) => a.documents.some((x) => x.id === d.id))
    const [first] = docs
    const back: (() => void)[] = []
    if (a.op === 'edit') return void Object.assign(a, { state: 'failed', error: 'changed' })
    try {
      if (!first) throw new Fail(404, 'not_found')
      if (a.kind === 'set_reminder') {
        const made: T.Deadline = { id: newId(), documentId: first.id, documentTitle: first.title, tenantId: first.tenantId, kind: 'reminder', date: isoDay(7), done: false, note: '' }
        db.deadlines.push(made)
        back.push(() => drop(db.deadlines, made.id))
      } else if (a.op === 'tag') {
        for (const d of docs) {
          const tag = db.tags.find((t) => t.tenantId === d.tenantId && a.summary.includes(`„${t.name}“`))
          if (!tag || d.tags.some((t) => t.id === tag.id)) continue
          d.tags = [...d.tags, tag]
          back.push(() => (d.tags = d.tags.filter((t) => t.id !== tag.id)))
        }
      } else if (a.op === 'trash') {
        for (const d of docs) {
          const { status } = owned(d.id)
          trash(d)
          back.push(() => (d.status = status))
        }
      } else if (a.op === 'delete') for (const d of docs) drop(db.documents, d.id)
      else if (a.op === 'share') {
        const share = addShare({ subject: 'document', subjectId: first.id, targetTenantId: db.directory.tenants.find((t) => t.name.startsWith('Jannis'))?.id ?? '', permission: 'read' })
        back.push(() => {
          drop(db.shares, share.id)
          first.shares = first.shares.filter((s) => s.id !== share.id)
          first.access.sharedVia = first.access.sharedVia.filter((s) => s.shareId !== share.id)
        })
      }
      Object.assign(a, { state: 'done', canUndo: back.length > 0 })
    } catch (err) {
      Object.assign(a, { state: 'failed', error: err instanceof Fail ? err.code : 'internal' })
    }
    // The server names no documents that a link cannot open.
    a.documents = a.documents.filter((x) => db.documents.some((d) => d.id === x.id && d.status !== 'trashed'))
    undos.set(a.id, () => back.forEach((f) => f()))
  }
  function actionOf(chatId: string | undefined, id: string | undefined) {
    const message = by(db.chats, chatId).messages.find((m) => m.actions.some((a) => a.id === id))
    if (!message) throw new Fail(404, 'not_found')
    return { message, action: by(message.actions, id) }
  }

  function ask(chat: T.ChatDetail, question: string, signal: AbortSignal): Response {
    chat.messages.push({ id: newId(), role: 'user', content: question, citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: new Date().toISOString() })
    if (chat.messages.length === 1) chat.title = question.slice(0, 60)
    return answer(chat, question, signal)
  }
  function askAgain(chat: T.ChatDetail, signal: AbortSignal): Response {
    const at = chat.messages.findLastIndex((m) => m.role === 'user')
    const question = chat.messages[at]
    if (!question) throw new Fail(409, 'conflict')
    // What was done stays; proposals go with the old answer.
    question.actions = chat.messages.splice(at).flatMap((m) => m.actions).filter((a) => a.state !== 'open')
    chat.messages.push(question)
    return answer(chat, question.content, signal)
  }
  function answer(chat: T.ChatDetail, question: string, signal: AbortSignal): Response {
    const now = () => new Date().toISOString()
    const hits = chat.documentId ? [{ document: by(db.documents, chat.documentId) }] : search(new URLSearchParams({ q: question, limit: '3' })).items.filter((h) => h.document.aiPolicy !== 'none')
    const citations = hits.map((h, i): T.Citation => ({ n: i + 1, documentId: h.document.id, title: h.document.title, page: 1, available: true }))
    const toolCalls = [{ name: 'search_documents', summary: question.slice(0, 80) }]
    const act = planned(chat, question, hits.map((h) => h.document))
    const content = act.length && chat.mode === 'read'
      ? 'Dieser Chat steht auf „Nur lesen“. Stell ihn unten um, dann kann ich das machen.'
      : act.length ? 'Das habe ich mir angesehen. Darunter steht, was geschieht.'
      : citations.length
      ? `Dazu habe ich ${citations.length === 1 ? 'ein Dokument' : `${citations.length} Dokumente`} gefunden.\n\n${hits.map((h, i) => `- **${h.document.title}**, ${h.document.correspondent?.name ?? h.document.tenantName} [${i + 1}]`).join('\n')}\n\nSoll ich eines davon genauer ansehen?`
      : 'Dazu finde ich in deinen Dokumenten nichts. Versuch es mit einem Namen oder einem Zeitraum.'
    const [asked] = chat.messages.slice(-1)
    const actions = asked?.actions ?? []
    if (asked) asked.actions = []
    const message: T.ChatMessage = {
      id: newId(), role: 'assistant', content, citations, toolCalls, actions, excludedNoAi: chat.documentId ? 0 : 1, createdAt: now(),
    }
    return stream(signal, (send, close) => {
      let stopped = false
      let finished = false
      let sent = ''
      void (async () => {
        const wait = (ms: number) => new Promise((r) => setTimeout(r, latency === 0 ? 0 : ms))
        await wait(300)
        send('tool', toolCalls[0])
        await wait(900)
        for (const { reach, ...a } of act) {
          // The mode of this moment counts, not that of the question.
          if (stopped || chat.mode === 'read') break
          send('tool', { name: a.kind, summary: '' })
          actions.push(a)
          if (reach === 'edit' ? chat.mode !== 'ask' : reach === 'wide' && chat.mode === 'auto') carryOut(a)
          send('action', { action: a })
          await wait(500)
        }
        for (const word of content.split(/(?<=\s)/)) {
          if (stopped) return
          sent += word
          send('delta', { text: word })
          await wait(28)
        }
        if (citations.length) send('citations', { items: citations })
        chat.messages.push(message)
        chat.updatedAt = now()
        finished = true
        send('done', { message })
        close()
      })()
      return () => {
        stopped = true
        // What was written before the reader left stays in the chat.
        if (!finished) chat.messages.push({ ...message, content: sent, citations: [], stopped: true })
        finished = true
      }
    })
  }

  // The order matters: the first pattern that fits wins.
  const routes: [string, Handler][] = [
    ['GET /auth/config', () => ({ oidc: true, local: true, demo: true }) satisfies T.AuthConfig],
    ['GET /auth/login', ({ url }) => {
      db.signedIn = true
      return new Response(null, { status: 302, headers: { Location: url.searchParams.get('next') || '/' } })
    }],
    ['POST /auth/local', async ({ body }) => {
      const b = await body<{ email: string; password: string }>()
      if (b.password !== db.password) throw new Fail(401, 'unauthorized')
      db.signedIn = true
      return me()
    }],
    ['POST /auth/logout', () => void (db.signedIn = false)],
    ['GET /me', () => me()],
    ['PATCH /me', async ({ body }) => {
      Object.assign(db.user, await body<Partial<T.User>>())
      return me()
    }],
    ['GET /events', ({ req }) => events(req.signal)],

    ['GET /tenants', () => list(db.tenants)],
    ['POST /tenants', async ({ body }) => {
      const b = await body<Pick<T.Tenant, 'kind' | 'name' | 'color'>>()
      if (!b.name?.trim()) throw new Fail(422, 'unprocessable', { name: 'required' })
      const member: T.Member = { userId: db.user.id, name: db.user.name, email: db.user.email, role: 'admin', pending: false }
      const t: T.Tenant = { id: newId(), kind: b.kind, name: b.name, color: b.color, role: 'admin', hasLogin: false, aiPolicyDefault: 'standard', members: [member] }
      db.tenants.push(t)
      db.directory.tenants.push({ id: t.id, name: t.name, kind: t.kind })
      return t
    }],
    ['GET /tenants/:id', ({ p }) => by(db.tenants, p.id)],
    ['PATCH /tenants/:id', async ({ p, body }) => Object.assign(by(db.tenants, p.id), await body<Partial<T.Tenant>>())],
    ['DELETE /tenants/:id', ({ p }) => {
      if (db.documents.some((d) => d.tenantId === p.id)) throw new Fail(409, 'conflict')
      drop(db.tenants, p.id)
    }],
    ['POST /tenants/:id/members', async ({ p, body }) => {
      const t = by(db.tenants, p.id)
      const b = await body<{ userId: string; role: T.Role }>()
      const user = by(db.directory.users, b.userId)
      if (t.members?.some((m) => m.userId === b.userId)) throw new Fail(409, 'conflict')
      const m: T.Member = { userId: user.id, name: user.name, email: `${user.name.split(' ')[0]?.toLowerCase()}@example.org`, role: b.role, pending: true }
      t.members = [...(t.members ?? []), m]
      return m
    }],
    ['PATCH /tenants/:id/members/:userId', async ({ p, body }) => {
      const m = by(db.tenants, p.id).members?.find((x) => x.userId === p.userId)
      if (!m) throw new Fail(404, 'not_found')
      return Object.assign(m, await body<{ role: T.Role }>())
    }],
    ['DELETE /tenants/:id/members/:userId', ({ p }) => {
      const t = by(db.tenants, p.id)
      t.members = t.members?.filter((m) => m.userId !== p.userId)
    }],
    ['POST /invitations/:id/accept', ({ p }) => {
      const t = by(db.invitations, p.id)
      drop(db.invitations, p.id)
      db.tenants.push({ ...t, role: 'viewer' })
      publish('membership', {})
    }],
    ['POST /invitations/:id/decline', ({ p }) => drop(db.invitations, p.id)],
    ['GET /directory', () => db.directory],

    ['GET /documents', ({ url }) => page(sortDocs(filterDocs(url.searchParams), url.searchParams).map(summary), url.searchParams)],
    ['POST /documents', async ({ req }) => {
      const form = await req.formData()
      const tenantId = String(form.get('tenantId') ?? db.user.personalTenantId)
      const items = form.getAll('file').map((f): T.UploadResult['items'][number] => {
        const name = f instanceof File ? f.name : 'dokument.pdf'
        const known = db.documents.find((d) => d.files[0]?.filename === name && d.tenantId === tenantId)
        if (known) return { filename: name, duplicateOf: known.id }
        const d = ingest(name.replace(/\.\w+$/, ''), tenantId, {
          aiPolicy: form.get('aiPolicy') === 'none' ? 'none' : 'standard',
          source: { kind: (form.get('source') as T.Document['source']['kind'] | null) ?? 'upload' },
          files: [{ role: 'original', mime: f instanceof File && f.type ? f.type : 'application/pdf', size: f instanceof File ? f.size : 0, filename: name, version: 1, own: false }],
        })
        return { filename: name, documentId: d.id }
      })
      return { items } satisfies T.UploadResult
    }],
    ['POST /documents/merge', async ({ body }) => ({ ids: [join((await body<{ ids: string[] }>()).ids)] })],
    ['POST /documents/:id/apart', ({ p }) => apart(p.id)],
    ['POST /documents/:id/separate', ({ p }) => separate(p.id)],
    ['POST /documents/bulk', async ({ body }) => {
      const b = await body<T.BulkRequest>()
      const result: T.BulkResult = { ok: [], failed: [], ...(b.action === 'share' ? { shareIds: [] } : {}) }
      for (const id of b.ids) {
        try {
          const d = b.action === 'addTags' || b.action === 'removeTags' || b.action === 'file' ? editable(id) : owned(id)
          if (b.action === 'file') fileDoc(d)
          else if (b.action === 'trash') trash(d)
          else if (b.action === 'restore') d.status = 'filed'
          else if (b.action === 'addTags') d.tags = [...d.tags, ...db.tags.filter((t) => b.tagIds?.includes(t.id) && !d.tags.includes(t))]
          else if (b.action === 'removeTags') d.tags = d.tags.filter((t) => !b.tagIds?.includes(t.id))
          else if (b.action === 'move') moveDoc(d, b.tenantId ?? '', b.withMail)
          else if (b.action === 'share') result.shareIds?.push(addShare({ subject: 'document', subjectId: id, targetTenantId: b.tenantId ?? '', permission: b.permission ?? 'read' }).id)
          else if (b.action === 'reprocess') process(d)
          else if (b.action === 'aiPolicy') d.aiPolicy = b.aiPolicy ?? d.aiPolicy
          else if (b.action === 'deletePermanently') {
            if (d.status !== 'trashed') throw new Fail(409, 'conflict')
            drop(db.documents, id)
          }
          result.ok.push(id)
        } catch (err) {
          result.failed.push({ id, code: err instanceof Fail ? err.code : 'internal' })
        }
      }
      return result
    }],
    ['GET /documents/:id', ({ p }) => sent(by(db.documents, p.id))],
    ['PATCH /documents/:id', async ({ p, body }) => {
      const b = await body<T.DocumentPatch>()
      // Recipients may always set their own tags and their own category.
      const overlay = Object.keys(b).every((k) => ['tagIds', 'addTagIds', 'removeTagIds', 'categoryId', 'was'].includes(k))
      const d = overlay && by(db.documents, p.id).access.sharedVia.length ? by(db.documents, p.id) : editable(p.id)
      if (b.title !== undefined && !b.title.trim()) throw new Fail(422, 'unprocessable', { title: 'required' })
      const shown = { title: d.title, docDate: d.docDate, correspondentName: d.correspondent?.name ?? null, categoryId: d.category?.id ?? null }
      for (const k of Object.keys(shown) as (keyof typeof shown)[]) {
        if (b.was?.[k] !== undefined && b[k] !== undefined && shown[k] && shown[k] !== b.was[k] && shown[k] !== b[k]) throw new Fail(409, 'conflict', { [k]: 'changed' })
      }
      if (b.title !== undefined) d.title = b.title
      if (b.docDate !== undefined) d.docDate = b.docDate
      if (b.lang !== undefined) d.lang = b.lang
      if (b.correspondentName !== undefined) {
        const known = db.correspondents.find((c) => c.name === b.correspondentName && c.tenantId === d.tenantId)
        d.correspondent = b.correspondentName ? { id: known?.id ?? newId(), name: b.correspondentName } : null
      }
      if (b.categoryId !== undefined) {
        const c = db.categories.find((x) => x.id === b.categoryId)
        d.category = c ? { id: c.id, name: c.name, key: c.key } : null
      }
      if (b.tagIds) {
        const all = [...db.tags, ...d.tags]
        const theirs = d.access.owner ? [] : d.tags.filter((t) => t.tenantId === d.tenantId)
        d.tags = [...theirs, ...b.tagIds.flatMap((id) => all.find((t) => t.id === id) ?? [])]
        d.suggestedTags = d.suggestedTags.filter((t) => !b.tagIds?.includes(t.id))
      }
      const { addTagIds: add = [], removeTagIds: remove = [] } = b
      const fresh = add.filter((id) => !d.tags.some((t) => t.id === id))
      d.tags = [...d.tags.filter((t) => !remove.includes(t.id)), ...db.tags.filter((t) => fresh.includes(t.id))]
      d.suggestedTags = d.suggestedTags.filter((t) => !remove.includes(t.id) && !add.includes(t.id))
      if (b.suggestedTagIds) d.suggestedTags = d.suggestedTags.filter((t) => b.suggestedTagIds?.includes(t.id))
      if (b.aiPolicy) {
        if (!d.access.owner) throw new Fail(403, 'forbidden')
        d.aiPolicy = b.aiPolicy
      }
      log(d, 'updated', { fields: [...new Set(Object.keys(b).filter((k) => k !== 'was').map((k) => (/TagIds$/.test(k) && k !== 'suggestedTagIds' ? 'tagIds' : k)))] })
      publishDoc(d)
      return d
    }],
    ['DELETE /documents/:id', ({ p, url }) => {
      const d = owned(p.id)
      if (url.searchParams.get('permanent') !== '1') return trash(d)
      if (d.status !== 'trashed') throw new Fail(409, 'conflict')
      drop(db.documents, p.id)
    }],
    ['POST /documents/:id/file', ({ p }) => {
      const d = editable(p.id)
      fileDoc(d)
      return d
    }],
    ['POST /documents/:id/unfile', ({ p }) => {
      const d = editable(p.id)
      unfileDoc(d)
      return d
    }],
    ['POST /documents/:id/restore', ({ p }) => {
      const d = owned(p.id)
      d.status = d.history.some((h) => h.action === 'filed') ? 'filed' : 'inbox'
      log(d, 'restored')
      publishDoc(d)
      return d
    }],
    ['POST /documents/:id/reprocess', ({ p }) => {
      const d = editable(p.id)
      process(d)
      return d
    }],
    ['POST /documents/:id/unlock', async ({ p, body }) => {
      const d = editable(p.id)
      const b = await body<{ password: string; remember: boolean }>()
      if (d.processing?.error !== 'pdf_encrypted' && d.processing?.error !== 'left_encrypted') throw new Fail(409, 'conflict')
      if (!b.password || b.password === 'falsch') throw new Fail(422, 'unprocessable', { password: b.password ? 'wrong' : 'required' })
      if (b.remember) db.pdfPasswords.push({ id: newId(), tenantId: d.tenantId, label: d.correspondent?.name ?? d.title, sender: '', createdAt: new Date().toISOString() })
      if (d.processing.error === 'pdf_encrypted') {
        d.pageCount = 2
        for (const f of d.files) {
          if (f.role === 'original') f.protection = 'password'
          if (f.role === 'archive') f.own = true
        }
      }
      log(d, 'unlocked')
      process(d)
      return { document: d, others: 0 } satisfies T.Unlocked
    }],
    ['POST /documents/:id/move', async ({ p, body }) => {
      const d = owned(p.id)
      const b = await body<{ tenantId: string; withMail?: boolean }>()
      moveDoc(d, b.tenantId, b.withMail)
      return d
    }],
    ['PUT /documents/:id/facts', async ({ p, body }) => {
      const d = editable(p.id)
      const { facts, was } = await body<{ facts: T.FactInput[]; was?: T.FactInput[] }>()
      const seen = was ?? d.facts
      const taken = d.facts.filter((f) => {
        const [old, next] = [seen, facts].map((l) => l.find((x) => x.key === f.key)?.value)
        return f.source === 'user' && old !== next && f.value !== old && f.value !== next
      })
      if (taken.length) throw new Fail(409, 'conflict', Object.fromEntries(taken.map((f) => [f.key, 'changed'])))
      d.facts = mergeFacts(d.facts, facts, seen).map((f) => (f.id.startsWith('new-') ? { ...f, id: newId() } : f))
      log(d, 'facts_changed')
      return d
    }],
    ['POST /documents/:id/handover', async ({ p, body }) => {
      const d = owned(p.id)
      const { tenantId } = await body<{ tenantId: string }>()
      const h: T.Handover = { id: newId(), documentId: d.id, title: d.title, fromTenantId: d.tenantId, fromName: d.tenantName, toTenantId: tenantId, toName: tenantName(tenantId), createdAt: new Date().toISOString() }
      db.handovers.push(h)
      return h
    }],
    ['GET /handovers', () => list(db.handovers)],
    ['POST /handovers/:id/accept', ({ p }) => {
      const h = by(db.handovers, p.id)
      drop(db.handovers, p.id)
      ingest(h.title, h.toTenantId, { status: 'inbox' })
    }],
    ['POST /handovers/:id/decline', ({ p }) => drop(db.handovers, p.id)],
    ['DELETE /handovers/:id', ({ p }) => drop(db.handovers, p.id)],
    ['POST /documents/:id/pages', async ({ p, body }) => {
      const d = editable(p.id)
      const { ops } = await body<{ ops: T.PageOp[] }>()
      const gone = ops.filter((o) => o.delete).length
      if (gone >= d.pageCount) throw new Fail(422, 'unprocessable', { ops: 'no_pages_left' })
      const now = sheets.get(d.id) ?? Array.from({ length: d.pageCount }, (_, i): Sheet => ({ page: i + 1, rotate: 0 }))
      sheets.set(d.id, now.flatMap((s, i) => {
        const op = ops.find((o) => o.page === i + 1)
        return op?.delete ? [] : [{ ...s, rotate: (s.rotate + (op?.rotate ?? 0)) % 360 }]
      }))
      d.pageCount -= gone
      for (const f of d.files) if (f.role === 'archive') f.version++
      log(d, 'pages_changed')
      return d
    }],
    ['POST /documents/:id/split', async ({ p, body }) => {
      const d = editable(p.id)
      const { ranges } = await body<{ ranges: [number, number][] }>()
      return { ids: ranges.map(([from, to]) => ingest(`${d.title} (${from}–${to})`, d.tenantId, { pageCount: to - from + 1 }).id) }
    }],
    ['GET /documents/:id/text', ({ p }) => ({ pages: textOf(by(db.documents, p.id)) })],
    ['POST /documents/:id/links', async ({ p, body }) => {
      const b = await body<T.LinkInput>()
      const link: T.Link = { ...b, id: newId(), title: b.title ?? db.documents.find((d) => d.id === b.targetId)?.title ?? b.url ?? '' }
      editable(p.id).links.push(link)
      return link
    }],
    ['DELETE /documents/:id/links/:linkId', ({ p }) => drop(editable(p.id).links, p.linkId)],
    ['GET /documents/:id/content/:kind', ({ req, p, url }) => {
      const d = by(db.documents, p.id)
      const letter = db.letters.get(d.id) ?? { accent: '#d9571c', body: [] }
      if (p.kind === 'thumbnail') {
        if (d.pageCount === 0) throw new Fail(404, 'not_found')
        return bytes(req, new TextEncoder().encode(thumbnail(d, letter)), 'image/svg+xml')
      }
      if (p.kind === 'rendered') {
        const res = bytes(req, new TextEncoder().encode(renderedHtml(d, letter)), 'text/html; charset=utf-8')
        res.headers.set('Content-Security-Policy', "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
        return res
      }
      if (d.pageCount === 0) return bytes(req, new TextEncoder().encode('%PDF-1.4 broken'), 'application/pdf')
      const res = p.kind === 'original' && d.mime === 'image/jpeg' ? bytes(req, new TextEncoder().encode(thumbnail(d, letter)), 'image/svg+xml') : bytes(req, pdf(d, letter, p.kind === 'archive' ? sheets.get(d.id) : undefined), 'application/pdf')
      if (url.searchParams.get('download')) res.headers.set('Content-Disposition', `attachment; filename="document.pdf"; filename*=UTF-8''${encodeURIComponent(d.title)}.pdf`)
      return res
    }],

    ...crud('tags', () => db.tags, (b): T.Tag => ({ id: newId(), tenantId: String(b.tenantId), name: String(b.name), color: String(b.color ?? '#5f6b66'), parentId: null, documentCount: 0 })),
    ...crud('correspondents', () => db.correspondents, (b): T.Correspondent => ({ id: newId(), tenantId: String(b.tenantId), name: String(b.name), aliases: [], emailDomains: [], ibans: [], documentCount: 0 })),
    ...crud('categories', () => db.categories, (b): T.Category => ({ id: newId(), tenantId: String(b.tenantId), key: null, name: String(b.name), color: String(b.color ?? '#5f6b66') })),
    ['POST /tags/:id/merge', async ({ p, body }) => {
      const from = by(db.tags, p.id)
      const { intoId, share } = await body<{ intoId: string; share?: boolean }>()
      const into = by(db.tags, intoId)
      const targets = (id: string) => db.shares.filter((s) => s.subject === 'tag' && s.subjectId === id).map((s) => s.targetName)
      const more = (a: T.Tag, b: T.Tag) => (targets(a.id).some((n) => !targets(b.id).includes(n)) ? db.documents.filter((d) => d.tags.includes(b) && !d.tags.includes(a)).length : 0)
      const names = [...new Set([...targets(from.id), ...targets(into.id)])]
      if (!share && more(into, from) + more(from, into) > 0) throw new Fail(409, 'would_share', { with: names.join(', '), documents: String(more(into, from) + more(from, into)) })
      for (const d of db.documents) if (d.tags.includes(from)) d.tags = [...new Set(d.tags.map((t) => (t === from ? into : t)))]
      into.documentCount = (into.documentCount ?? 0) + (from.documentCount ?? 0)
      drop(db.tags, from.id)
    }],
    ['POST /correspondents/:id/merge', async ({ p, body }) => {
      const from = by(db.correspondents, p.id)
      const into = by(db.correspondents, (await body<{ intoId: string }>()).intoId)
      for (const d of db.documents) if (d.correspondent?.id === from.id) d.correspondent = { id: into.id, name: into.name }
      into.aliases.push(from.name)
      into.documentCount = (into.documentCount ?? 0) + (from.documentCount ?? 0)
      drop(db.correspondents, from.id)
    }],

    ['POST /categories/:id/merge', async ({ p, body }) => {
      const from = by(db.categories, p.id)
      const into = by(db.categories, (await body<{ intoId: string }>()).intoId)
      if (from.id === into.id || from.tenantId !== into.tenantId) throw new Fail(422, 'unprocessable', { intoId: 'invalid' })
      for (const d of db.documents) if (d.category?.id === from.id) d.category = { id: into.id, name: into.name, key: into.key }
      drop(db.categories, from.id)
    }],

    ['GET /shares', () => list(db.shares)],
    ['POST /shares', async ({ body }) => addShare(await body<T.ShareInput>())],
    ['PATCH /shares/:id', async ({ p, body }) => {
      const { permission } = await body<Pick<T.Share, 'permission'>>()
      const s = by(db.shares, p.id)
      if (s.ownerTenantId && !db.tenants.some((t) => t.id === s.ownerTenantId)) throw new Fail(403, 'forbidden')
      s.permission = permission
      for (const d of db.documents) for (const x of d.shares) if (x.id === s.id) x.permission = permission
      return s
    }],
    ['DELETE /shares/:id', ({ p }) => {
      const shared = by(db.shares, p.id)
      // Editors of either side may end it.
      if (!db.tenants.some((t) => (t.id === shared.ownerTenantId || t.id === shared.targetTenantId) && (t.role === 'editor' || t.role === 'admin'))) throw new Fail(403, 'forbidden')
      drop(db.shares, p.id)
      for (const d of db.documents) {
        if (d.shares.some((s) => s.id === p.id)) log(d, 'unshared')
        d.shares = d.shares.filter((s) => s.id !== p.id)
        d.access.sharedVia = d.access.sharedVia.filter((s) => s.shareId !== p.id)
      }
      db.documents = db.documents.filter((d) => d.access.owner || d.access.sharedVia.length > 0)
      if (shared.subject !== 'document') publish('membership', {})
    }],
    ['POST /channels', async ({ body }) => {
      const { login, ...b } = await body<Omit<T.Channel, 'id' | 'lastOkAt' | 'lastError' | 'problem'> & { login?: string }>()
      if (!b.name?.trim()) throw new Fail(422, 'unprocessable', { name: 'required' })
      if (b.kind === 'smtp' && !receivesMail) throw new Fail(422, 'unprocessable', { kind: 'no_receiver' })
      if (b.kind === 'watch' && !db.user.isAdmin) throw new Fail(403, 'forbidden')
      const c: T.Channel = { ...b, id: newId(), config: login ? useLogin(login, b.config) : channelConfig(b.kind, b.config, null), lastOkAt: null, lastError: null, problem: null, mine: true }
      db.channels.push(c)
      return once(c, b.config)
    }],
    ['PATCH /channels/:id', async ({ p, body }) => {
      const c = by(db.channels, p.id)
      const { config, login, ...b } = await body<Partial<T.Channel> & { login?: string }>()
      if (login) Object.assign(c, { config: useLogin(login, c.config), lastError: null, problem: null })
      if (config?.password) Object.assign(c, { lastError: null, problem: null })
      if (config && c.kind === 'watch' && config.path !== c.config.path && !db.user.isAdmin) throw new Fail(403, 'forbidden')
      Object.assign(c, b, config ? { config: channelConfig(c.kind, config, c.config) } : {})
      return once(c, config)
    }],
    ...crud('channels', () => db.channels, (b): T.Channel => ({ enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: {}, ...(b as Partial<T.Channel>), id: newId(), lastOkAt: null, lastError: null, problem: null, mine: true }) as T.Channel),
    ['POST /channels/:id/test', ({ p }) => {
      const c = by(db.channels, p.id)
      if (!c.lastError) c.lastOkAt = new Date().toISOString()
      publish('channel', { id: c.id })
      return { ok: !c.lastError, detail: c.lastError ?? 'connected', problem: c.problem ?? '' }
    }],
    // As on a server that is registered at Google only.
    ['GET /mailboxes', () => ({ signIn: { google: true, microsoft: false }, server: { host: 'mail.example.org', name: 'Vereinspost' } })],
    ['POST /mailboxes/find', async ({ body }) => {
      const { address } = await body<{ address: string }>()
      const domain = address.split('@')[1]?.toLowerCase() ?? ''
      if (!domain.includes('.')) throw new Fail(422, 'unprocessable', { address: 'invalid' })
      const known = MAIL_HOSTS.find((m) => m.domains.test(domain))
      if (known) return { provider: known.provider, host: known.host, port: 993, own: false } satisfies T.FoundMailbox
      return (domain === 'example.org' ? { provider: 'other', host: 'imap.example.org', port: 993, own: true } : { provider: '', own: true }) satisfies T.FoundMailbox
    }],
    ['POST /mailboxes/server', async ({ body }) => {
      const b = await body<{ address?: string } & T.MailServer>()
      return { host: (b.host ?? b.address?.split('@')[1] ?? '').endsWith('example.org') ? 'mail.example.org' : '' }
    }],
    ['POST /mailboxes/login', async ({ body }) => {
      const b = await body<{ provider: T.MailProvider; kind?: 'imap' | 'jmap'; config: T.Channel['config'] }>()
      if (b.config.password === 'falsch') return { problem: 'login_refused', detail: 'The mail server refuses user name or password.' }
      const host = MAIL_HOSTS.find((m) => m.provider === b.provider)?.host
      return keepLogin({ id: newId(), kind: b.kind ?? 'imap', provider: b.provider, username: String(b.config.username) }, host ? { host, port: 993 } : b.config)
    }],
    ['POST /mailboxes/sign-in', async ({ body }) => {
      const b = await body<{ auth: T.MailAuth; address?: string; channelId?: string }>()
      const address = b.channelId ? String(by(db.channels, b.channelId).config.username) : (b.address ?? '')
      if (b.auth === 'server') {
        const l = keepLogin({ id: newId(), kind: 'jmap', provider: 'other', username: address || 'mara@example.org', auth: b.auth }, { url: 'https://mail.example.org' })
        return { url: `/settings/channels/${b.channelId ?? 'new'}?auth=server&login=${l.id}` }
      }
      const l = keepLogin({ id: newId(), kind: 'imap', provider: b.auth === 'google' ? 'gmail' : 'outlook', username: address, auth: b.auth }, { host: b.auth === 'google' ? 'imap.gmail.com' : 'outlook.office365.com', port: 993 })
      return { url: `/settings/channels/${b.channelId ?? 'new'}?auth=${b.auth}&login=${l.id}` }
    }],
    ['GET /mailboxes/:id', ({ p }) => mailbox(p.id).login],
    ['GET /mailboxes/:id/accounts', ({ p }) => list(accountsOf(p.id))],
    ['POST /mailboxes/:id/channels', async ({ p, body }) => {
      const { accounts } = await body<{ accounts: { id: string; tenantId: string }[] }>()
      const known = accountsOf(p.id)
      const config = useLogin(p.id, { folder: '*', sinceDays: 0, choose: true })
      const made = accounts.map(({ id, tenantId }): T.Channel => {
        const name = by(known, id).name
        return { id: newId(), tenantId, kind: 'jmap', name, enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: { ...config, username: name, accountId: id }, lastOkAt: null, lastError: null, problem: null, mine: true }
      })
      db.channels.push(...made)
      return list(made)
    }],
    ['GET /mailboxes/:id/folders', ({ p }) => list(mailbox(p.id).folders)],
    ['POST /mailboxes/:id/folders', async ({ p, body }) => void mailbox(p.id).folders.push({ name: (await body<{ name: string }>()).name, mails: 0 })],
    ['POST /mailboxes/:id/preview', async ({ p, body }) => {
      const b = await body<{ folder: string; sinceDays: number }>()
      const all = mailbox(p.id).folders.find((f) => f.name === b.folder)?.mails ?? 0
      const mails = b.sinceDays === 0 ? all : Math.min(all, Math.ceil((all * b.sinceDays) / 400))
      return { mails, withAttachments: Math.floor(mails * 0.75), more: mails > 1000 } satisfies T.MailPreview
    }],
    ['GET /channels/:id/mails', ({ p, url }) => mailsOf(p.id).mails(url.searchParams)],
    ['GET /channels/:id/mails/summary', ({ p }) => mailsOf(p.id).choices(by(db.channels, p.id).aiPolicy === 'none')],
    ['GET /channels/:id/mails/senders', ({ p, url }) => mailsOf(p.id).senders(url.searchParams)],
    ['GET /channels/:id/mails/look', ({ p, url }) => mailsOf(p.id).look(url.searchParams.get('key'))],
    ['POST /channels/:id/mails/decide', async ({ p, body }) => mailsOf(p.id).decide(await body())],
    ['POST /channels/:id/mails/rule', async ({ p, body }) => mailsOf(p.id).rule(await body())],
    ['POST /channels/:id/mails/judge', async ({ p, body }) => { const b = await body<{ on: boolean; senders?: boolean }>(); mailsOf(p.id).judge(b.on, b.senders) }],
    ['POST /channels/:id/mails/take', ({ p }) => {
      const c = by(db.channels, p.id)
      if (!mailsOf(p.id).choices(false).since && c.autoFile === 'off') c.autoFile = 'always'
      return mailsOf(p.id).take()
    }],
    ['POST /channels/:id/mails/undo', async ({ p, body }) => mailsOf(p.id).undo((await body<{ batch: string }>()).batch)],
    ['GET /channels/:id/folders', ({ p }) => list(by(db.channels, p.id) && FOLDERS)],
    ['POST /channels/:id/folders', () => undefined],
    ['POST /channels/:id/scan', ({ p }) => {
      const c = by(db.channels, p.id)
      later(stepMs, () => ingest(`scan_${String(serialScan++).padStart(4, '0')}`, c.tenantId, { source: { kind: 'escl', channelId: c.id, channelName: c.name } }))
    }],
    ['GET /pdf-passwords', () => list(db.pdfPasswords)],
    ['POST /pdf-passwords', async ({ body }) => {
      const b = await body<{ tenantId: string; label: string; sender?: string }>()
      const x: T.PdfPassword = { id: newId(), tenantId: b.tenantId, label: b.label, sender: b.sender ?? '', createdAt: new Date().toISOString() }
      db.pdfPasswords.push(x)
      return x
    }],
    ['DELETE /pdf-passwords/:id', ({ p }) => drop(db.pdfPasswords, p.id)],

    ['GET /search/quick', ({ url }) => {
      const q = (url.searchParams.get('q') ?? '').toLowerCase()
      const has = (s: string) => q !== '' && s.toLowerCase().includes(q)
      return {
        documents: search(new URLSearchParams({ q, limit: '5' })).items.map((h) => h.document),
        tags: db.tags.filter((t) => has(t.name)).slice(0, 5),
        correspondents: db.correspondents.filter((c) => has(c.name)).slice(0, 5),
      } satisfies T.QuickResult
    }],
    ['GET /search', ({ url }) => search(url.searchParams)],

    ['GET /chats', ({ url }) => {
      const q = (url.searchParams.get('q') ?? '').toLowerCase()
      const found = db.chats.filter((c) => !q || c.title.toLowerCase().includes(q) || c.messages.some((m) => m.content.toLowerCase().includes(q)))
      return list(found.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)).map(({ messages: _, ...c }) => c))
    }],
    ['POST /chats', async ({ body }) => {
      const b = await body<Partial<T.Chat>>()
      const c: T.ChatDetail = { id: newId(), title: b.title ?? '', tenantScope: b.tenantScope ?? null, documentId: b.documentId ?? null, mode: b.mode ?? 'read', updatedAt: new Date().toISOString(), messages: [] }
      db.chats.push(c)
      return c
    }],
    ['GET /chats/:id', ({ p }) => {
      const chat = by(db.chats, p.id)
      return { ...chat, messages: chat.messages.map((m) => ({ stopped: false, ...m })) }
    }],
    ['PATCH /chats/:id', async ({ p, body }) => Object.assign(by(db.chats, p.id), await body<Partial<T.Chat>>())],
    ['DELETE /chats/:id', ({ p }) => drop(db.chats, p.id)],
    ['POST /chats/:id/messages', async ({ req, p, body }) => ask(by(db.chats, p.id), (await body<{ content: string }>()).content, req.signal)],
    ['POST /chats/:id/regenerate', ({ req, p }) => askAgain(by(db.chats, p.id), req.signal)],
    ['POST /chats/:id/actions/:actionId', async ({ p, body }) => {
      const { message, action } = actionOf(p.id, p.actionId)
      const { confirm } = await body<{ confirm: boolean }>()
      if (action.state !== 'open') throw new Fail(409, 'conflict')
      if (confirm) carryOut(action)
      else action.state = 'rejected'
      return message
    }],
    ['POST /chats/:id/actions/:actionId/undo', ({ p }) => {
      const { message, action } = actionOf(p.id, p.actionId)
      if (!action.canUndo) throw new Fail(409, 'conflict')
      undos.get(action.id)?.()
      Object.assign(action, { state: 'undone', canUndo: false, failed: [], error: undefined })
      return message
    }],

    ['GET /deadlines', ({ url }) => {
      const q = url.searchParams
      const done = q.get('done')
      return list(db.deadlines.filter((d) => (!q.get('from') || d.date >= (q.get('from') ?? '')) && (!q.get('to') || d.date <= (q.get('to') ?? '')) && (done === null || d.done === (done === 'true')) && (!q.get('tenant') || d.tenantId === q.get('tenant'))).sort((a, b) => a.date.localeCompare(b.date)))
    }],
    ['POST /deadlines', async ({ body }) => {
      const b = await body<{ documentId: string; date: string; note: string }>()
      const doc = by(db.documents, b.documentId)
      const d: T.Deadline = { id: newId(), documentId: doc.id, documentTitle: doc.title, tenantId: doc.tenantId, kind: 'reminder', date: b.date, done: false, note: b.note }
      db.deadlines.push(d)
      publish('deadline', { id: d.id })
      return d
    }],
    ['PATCH /deadlines/:id', async ({ p, body }) => {
      const d = by(db.deadlines, p.id)
      const b = await body<{ done?: boolean; date?: string; note?: string }>()
      if ((b.date !== undefined || b.note !== undefined) && d.kind !== 'reminder') throw new Fail(409, 'conflict')
      Object.assign(d, b)
      publish('deadline', { id: d.id })
      return d
    }],
    ['DELETE /deadlines/:id', ({ p }) => {
      if (by(db.deadlines, p.id).kind !== 'reminder') throw new Fail(409, 'conflict')
      drop(db.deadlines, p.id)
      publish('deadline', { id: p.id })
    }],
    ['GET /calendar-token', () => ({ ...db.calendar })],
    ['POST /calendar-token', () => ({ ...(db.calendar = { url: `https://akten.example.org/calendar/demo-${newId().slice(-6)}.ics`, off: false }) })],
    ['POST /calendar-token/enable', () => ({ ...Object.assign(db.calendar, { off: false }) })],
    ['GET /stats', ({ url }) => stats(url.searchParams)],
    ['GET /stats/spending', ({ url }) => statsSpending(url.searchParams)],
    ['GET /stats/filing', ({ url }) => statsFiling(url.searchParams)],
    ['GET /stats/fips', ({ url }) => statsFips(url.searchParams)],
    ['GET /stats/documents', ({ url }) => {
      const items = statsLists(url.searchParams)[url.searchParams.get('list') as T.StatsList]
      if (!items) throw new Fail(400, 'bad_request')
      return { items: items.slice(0, 200), total: items.length }
    }],
    ['GET /stacks', () => {
      const there = (id: string) => db.documents.some((d) => d.id === id && (d.status === 'inbox' || d.status === 'filed'))
      return { open: db.stacks.open.filter((s) => s.documents.every((d) => there(d.id))), joined: db.stacks.joined.filter((j) => there(j.document.id) || db.documents.some((d) => d.id === j.document.id && d.status === 'processing')) }
    }],
    ['POST /stacks/:id/join', async ({ p, body }) => {
      const { ids } = await body<{ ids: string[] }>()
      const found = db.stacks.open.find((s) => s.id === p.id)
      if (!found) throw new Fail(404, 'not_found')
      if (ids.length < 2 || ids.some((id) => !found.documents.some((d) => d.id === id))) throw new Fail(422, 'unprocessable', { ids: 'invalid' })
      db.stacks.open = db.stacks.open.filter((s) => s !== found)
      const whole = join(ids)
      accepted.set(found.id, { found, whole })
      return { id: whole }
    }],
    ['POST /stacks/:id/undo', ({ p }) => {
      const was = accepted.get(p.id)
      if (!was) throw new Fail(404, 'not_found')
      apart(was.whole)
      accepted.delete(p.id)
      db.stacks.open.push(was.found)
    }],
    ['POST /stacks/:id/refuse', ({ p }) => {
      if (!db.stacks.open.some((s) => s.id === p.id)) throw new Fail(404, 'not_found')
      db.stacks.open = db.stacks.open.filter((s) => s.id !== p.id)
    }],
    ['GET /duplicates', () => ({ open: db.duplicates.filter((p) => p.documents.every(({ id }) => db.documents.some((d) => d.id === id && (d.status === 'inbox' || d.status === 'filed')))) })],
    ['POST /duplicates/:id/merge', async ({ p, body }) => {
      const { main: id } = await body<{ main: string }>()
      const found = by(db.duplicates, p.id)
      const second = found.documents.find((d) => d.id !== id)
      if (!second || !found.documents.some((d) => d.id === id)) throw new Fail(422, 'unprocessable', { main: 'invalid' })
      const main = owned(id)
      const copy = owned(second.id)
      const part = (d: T.DocumentDetail) => ({ id: d.id, title: d.title, pageCount: d.pageCount })
      behind.set(copy.id, copy.status)
      merged.set(copy.id, found)
      main.duplicates.push(part(copy))
      Object.assign(copy, { status: 'part', partOf: part(main), duplicateOf: main.id })
      db.duplicates = db.duplicates.filter((x) => x !== found)
      publishDoc(main)
      publishDoc(copy)
      return { id: main.id, copyId: copy.id }
    }],
    ['POST /duplicates/:id/refuse', ({ p }) => {
      const found = by(db.duplicates, p.id)
      db.duplicates = db.duplicates.filter((x) => x !== found)
    }],
    ['GET /tips', () => ({ items: db.tips })],
    ['POST /tips/:key/dismiss', ({ p }) => void (db.tips = db.tips.filter((t) => t.key !== p.key))],
    ['GET /jobs', ({ url }) => list(db.jobs.filter((j) => !url.searchParams.get('state') || j.state === url.searchParams.get('state')))],
    ['POST /jobs/:id/retry', ({ p }) => {
      const j = by(db.jobs, p.id)
      j.state = 'queued'
      delete j.error
      publish('job', { id: j.id, state: j.state })
      later(stepMs, () => {
        j.state = 'done'
        publish('job', { id: j.id, state: j.state })
      })
    }],
    ['GET /push/subscriptions', () => list(db.pushEndpoints.map((endpoint) => ({ endpoint })))],
    ['POST /push/subscriptions', async ({ body }) => void db.pushEndpoints.push((await body<{ endpoint: string }>()).endpoint)],
    ['DELETE /push/subscriptions', async ({ body }) => {
      const { endpoint } = await body<{ endpoint: string }>()
      db.pushEndpoints = db.pushEndpoints.filter((e) => e !== endpoint)
    }],
    ['GET /webhooks', () => list(db.webhooks)],
    ['POST /webhooks', async ({ body }) => {
      const b = await body<{ tenantId: string; url: string }>()
      checkAddress('url', b.url)
      const w: T.Webhook = { id: newId(), tenantId: b.tenantId, url: b.url, enabled: true, lastStatus: null, lastAt: null, createdBy: { id: db.user.id, name: db.user.name } }
      db.webhooks.push(w)
      return { ...w, secret: 'demo-secret-shown-once' } satisfies T.WebhookCreated
    }],
    ['POST /webhooks/:id/enable', ({ p }) => Object.assign(by(db.webhooks, p.id), { enabled: true, createdBy: { id: db.user.id, name: db.user.name } })],
    ['DELETE /webhooks/:id', ({ p }) => drop(db.webhooks, p.id)],
    ['GET /integrations/firefly', ({ url }) => {
      const tenantId = url.searchParams.get('tenant') ?? db.user.personalTenantId
      return db.firefly.get(tenantId) ?? ({ enabled: false, baseUrl: '', hasToken: false, createdBy: null } satisfies T.Firefly)
    }],
    ['PUT /integrations/firefly', async ({ url, body }) => {
      const tenantId = url.searchParams.get('tenant') ?? db.user.personalTenantId
      const { token, ...b } = await body<T.FireflyInput>()
      const old = db.firefly.get(tenantId)
      const { origin } = b.enabled || b.baseUrl ? checkAddress('baseUrl', b.baseUrl) : { origin: '' }
      const keep = Boolean(old?.hasToken) && (!origin || origin === new URL(old?.baseUrl ?? '').origin)
      if (b.enabled && !token && !keep) throw new Fail(422, 'unprocessable', { token: 'required' })
      const next: T.Firefly = { enabled: b.enabled, baseUrl: b.baseUrl, hasToken: Boolean(token) || keep, createdBy: keep && !token ? old!.createdBy : { id: db.user.id, name: db.user.name } }
      db.firefly.set(tenantId, next)
      return next
    }],
    ['GET /integrations/firefly/suggestions', ({ url }) => {
      const [tenant, document] = [url.searchParams.get('tenant'), url.searchParams.get('document')]
      return list(db.fireflySuggestions.filter((s) => {
        const d = db.documents.find((x) => x.id === s.documentId)
        return d && d.status !== 'trashed' && d.status !== 'part' && (!tenant || d.tenantId === tenant) && (!document || d.id === document)
      }))
    }],
    ['POST /integrations/firefly/suggestions/:id/accept', ({ p }) => {
      const s = by(db.fireflySuggestions, p.id)
      const d = editable(s.documentId)
      d.links.push({ id: newId(), kind: 'firefly', title: s.title, url: s.url })
      db.fireflySuggestions = db.fireflySuggestions.filter((x) => x.documentId !== s.documentId)
      publishDoc(d)
    }],
    ['POST /integrations/firefly/suggestions/:id/dismiss', ({ p }) => drop(db.fireflySuggestions, p.id)],
    ['GET /exports', () => list(db.exports)],
    ['POST /exports', async ({ body }) => {
      const b = await body<T.ExportInput>()
      const x: T.Export = { id: newId(), tenantId: b.tenantId, format: b.format, state: 'queued', volumes: [], createdAt: new Date().toISOString(), finishedAt: null }
      db.exports.unshift(x)
      later(stepMs * 2, () => {
        const year = new Date().getFullYear()
        const parts = b.byYear ? [year - 2, year - 1, year].map((y) => [y, y]) : b.volumeSize ? [[year - 6, year - 1], [year - 1, year]] : [[year - 6, year]]
        const volumes = parts.map(([from, to], i) => ({ n: i + 1, filename: `export-${i + 1}of${parts.length}.${x.format}`, size: Math.min(b.volumeSize ?? 820_000_000, 820_000_000 / parts.length), fromYear: from ?? null, toYear: to ?? null }))
        Object.assign(x, { state: 'done', volumes, finishedAt: new Date().toISOString() } satisfies Partial<T.Export>)
        publish('job', { id: x.id, state: 'done' })
      })
      return x
    }],
    ['GET /exports/:id/volumes/:n', ({ req }) => bytes(req, new TextEncoder().encode('mock export volume'), 'application/octet-stream')],
    ['GET /me/ai', () => myAi()],
    ['POST /me/ai/own/models', async ({ body }) => {
      const b = await body<T.OwnAiInput>()
      return b.key === 'wrong' ? { items: [], problem: 'key' } : { items: ['example/large', 'example/small', 'BAAI/bge-m3'] }
    }],
    ['POST /me/ai/own/test', async ({ body }) => tryAi(await body<T.OwnAiInput>())],
    ['PUT /me/ai/own', async ({ body }) => {
      const b = await body<T.OwnAiInput>()
      const test = tryAi(b)
      if (!test.usable) throw new Fail(422, 'ai_not_usable')
      ownAi.own = {
        kind: b.kind, baseUrl: b.baseUrl?.replace(/\/+$/, '') ?? '', hasScanKey: b.scanKey === undefined ? (ownAi.own?.hasScanKey ?? false) : b.scanKey !== '', modelChat: b.modelChat ?? '', modelExtract: b.modelExtract || b.modelChat || '',
        meaning: test.items.some((i) => i.what === 'meaning' && i.ok), cap: ownAi.own?.cap ?? null, spent: ownAi.own?.spent ?? { chat: 0.42, documents: 0.31, search: 0.002, total: 0.732 }, priced: b.kind === 'hetzner', eurPerUsd: null, problem: null, problemAt: null, refusal: null, waiting: 0,
      }
      return myAi()
    }],
    ['PATCH /me/ai/own', async ({ body }) => {
      if (!ownAi.own) throw new Fail(404, 'not_found')
      ownAi.own.cap = (await body<{ cap: number | null }>()).cap
      return myAi()
    }],
    ['DELETE /me/ai/own', () => {
      ownAi.own = null
      for (const t of ownAi.tenants.values()) if (t.goes === 'mine') t.goes = 'installation'
      return myAi()
    }],
    ['PATCH /me/ai/tenants/:id', async ({ p, body }) => {
      const id = p.id ?? ''
      if (!myAi().tenants.some((t) => t.id === id)) throw new Fail(404, 'not_found')
      const change = await body<{ goes?: 'mine' | 'installation'; others?: boolean }>()
      const before = ownAi.tenants.get(id)
      ownAi.tenants.set(id, change.goes ? { others: before?.others ?? false, ...change, setBy: db.user.name, setByMe: true, setAt: new Date().toISOString() } : { ...before, ...change })
      return myAi()
    }],
    ['GET /admin/ai', () => aiCosts()],
    ['PATCH /admin/ai', async ({ body }) => {
      const change = await body<Partial<T.AiCosts>>()
      Object.assign(db.ai, change, 'totalCap' in change && { totalCapChosen: true })
      for (const p of db.ai.items) if (p.capMode === 'default' && p.userId) p.cap = db.ai.userCap
      return aiCosts()
    }],
    ['PUT /admin/ai/users/:id', async ({ p, body }) => {
      const person = db.ai.items.find((x) => x.userId === p.id)
      if (!person) throw new Fail(404, 'not_found')
      const b = await body<{ allowed?: boolean; capMode?: T.AiPerson['capMode']; cap?: number }>()
      if (b.allowed !== undefined) person.allowed = b.allowed
      if (b.capMode) Object.assign(person, { capMode: b.capMode, ownCap: b.capMode === 'own' ? (b.cap ?? 0) : null, cap: b.capMode === 'own' ? (b.cap ?? 0) : b.capMode === 'none' ? null : db.ai.userCap })
      return aiCosts()
    }],
    ['GET /admin/users', () => list(db.adminUsers)],
    ['POST /admin/users', async ({ body }) => {
      const b = await body<{ name: string; email: string; isAdmin?: boolean }>()
      const u: T.AdminUser = { id: newId(), name: b.name, email: b.email, isAdmin: b.isAdmin ?? false, disabled: false, hasOidc: false, hasLocal: true, tenantId: newId(), createdAt: new Date().toISOString(), waitingSince: null, byGroup: false, aiAllowed: b.isAdmin ?? false, signInBy: null }
      db.adminUsers.push(u)
      return u
    }],
    ['PATCH /admin/users/:id', async ({ p, body }) => {
      const { password: _, waiting, ...b } = await body<Partial<T.AdminUser> & { password?: string; waiting?: true }>()
      const u = by(db.adminUsers, p.id)
      if (waiting) Object.assign(u, { disabled: true, waitingSince: new Date().toISOString() })
      else if (b.disabled !== undefined) u.waitingSince = null
      return Object.assign(u, b)
    }],
    ['GET /auth/waiting', () => {
      if (!db.signedIn) throw new Fail(401, 'unauthorized')
      return { waiting: db.waiting, name: db.user.name, email: db.user.email, admins: ['Jannis Winterfeld'], byGroup: db.access.approvedGroup !== '' } satisfies T.Waiting
    }],
    ['GET /admin/access', () => db.access],
    ['PATCH /admin/access', async ({ body }) => Object.assign(db.access, await body<Partial<T.AccessSettings>>())],
    ['GET /admin/status', () =>
      ({
        version: '0.1.0-mock', ocrProvider: 'mistral', ai: true,
        models: { chat: 'zai-org/GLM-5.3', extract: 'zai-org/GLM-5.3-Flash', sort: 'zai-org/GLM-5.3-Flash', embed: 'BAAI/bge-m3', ocr: 'mistral-ocr-latest' },
        efforts: { chat: 'low', extract: 'low', sort: 'low' },
        documents: Object.fromEntries([...Map.groupBy(db.documents, (d) => d.status)].map(([status, x]) => [status, x.length])),
        jobs: [...Map.groupBy(db.jobs, (j) => `${j.kind}:${j.state}`).values()].flatMap(([j, ...rest]) => (j ? [{ kind: j.kind, state: j.state, count: rest.length + 1, oldestSeconds: 40 }] : [])),
        blobBytes: 3_870_000_000, blobCount: 5120,
      }) satisfies T.AdminStatus],
    ['GET /connected-apps', () => list(db.connectedApps)],
    ['DELETE /connected-apps/:id', ({ p }) => drop(db.connectedApps, p.id)],
    // The word of the real server is packed. Here it is the name of a case.
    ['GET /oauth/request', ({ url }) => connectRequest(url.searchParams.get('request') ?? '')],
    ['POST /oauth/consent', async ({ body }) => {
      const b = await body<{ request: string; allow: boolean; tenants: string[] | null }>()
      const { app } = connectRequest(b.request)
      if (!app) throw new Fail(400, 'bad_app_request')
      if (b.tenants?.length === 0) throw new Fail(422, 'unprocessable', { tenants: 'required' })
      if (b.allow) db.connectedApps.unshift({ id: newId(), name: app.name, host: app.host, tenants: b.tenants, connectedAt: new Date().toISOString(), lastUsedAt: null })
      return { redirect: `https://${app.host}/callback?${b.allow ? 'code=afx_demo' : 'error=access_denied'}` } satisfies T.ConnectRequest
    }],
    ['POST /me/restored', () => { db.restoredTo = null }],
    ...backupRoutes({ db: () => db.backup, newId, later, stepMs }),
    ['GET /admin/backup/restored', () => {
      const { restored } = db.backup.status
      if (!restored) throw new Fail(404, 'not_found')
      return {
        to: restored.to,
        people: db.adminUsers.map((u) => ({ name: u.name, email: u.email, admin: u.isAdmin, blocked: u.disabled })),
        members: [{ archive: 'Eltern', name: 'Jannis Winterfeld', role: 'editor', pending: false }],
        shares: [{ from: 'Mara Winterfeld', to: 'Eltern', documents: 3, groups: 1 }],
      } satisfies T.BackupReview
    }],
    ['POST /admin/backup/resume', () => {
      const { restored } = db.backup.status
      if (restored) restored.resumedAt ??= new Date().toISOString()
    }],
    ['GET /api-tokens', () => list(db.apiTokens)],
    ['POST /api-tokens', async ({ body }) => {
      const t: T.ApiToken = { id: newId(), name: (await body<{ name: string }>()).name, createdAt: new Date().toISOString(), expiresAt: null, lastUsedAt: null, off: false }
      db.apiTokens.push(t)
      return { ...t, token: 'af_demo_token_shown_once' } satisfies T.ApiToken
    }],
    ['POST /api-tokens/:id/enable', ({ p }) => Object.assign(by(db.apiTokens, p.id), { off: false })],
    ['DELETE /api-tokens/:id', ({ p }) => drop(db.apiTokens, p.id)],
  ]
  let serialScan = 43

  // Sign-ins to mailboxes that are no channel yet.
  const mailboxes = new Map<string, { login: T.MailboxLogin; config: T.Channel['config']; folders: T.MailFolder[] }>()
  const mailbox = (id: string) => {
    const m = mailboxes.get(id)
    if (!m) throw new Fail(404, 'not_found')
    return m
  }
  const accountsOf = (id: string): T.MailAccount[] => [
    { id: 'main', name: mailbox(id).login.username, main: true },
    { id: 'club', name: 'verein@example.org', main: false },
  ]
  function keepLogin(login: T.MailboxLogin, { password: _p, ...config }: T.Channel['config']) {
    mailboxes.set(login.id, { login, config: { ...config, username: login.username, provider: login.provider, hasPassword: !login.auth, ...(login.auth ? { auth: login.auth } : {}) }, folders: FOLDERS.map((f) => ({ ...f })) })
    return login
  }
  function useLogin(id: string, config: T.Channel['config']): T.Channel['config'] {
    const m = mailboxes.get(id)
    if (!m) throw new Fail(422, 'unprocessable', { login: 'invalid' })
    mailboxes.delete(id)
    return { ...config, ...m.config }
  }

  /** What the server makes of a channel's settings: the password never comes back, the mail server is filled in. */
  function channelConfig(kind: T.Channel['kind'], next: T.Channel['config'], old: T.Channel['config'] | null): T.Channel['config'] {
    const { password, generatePassword, hasPassword: _h, smtpHost: _s, smtpPort: _p, smtpSecurity: _t, ...rest } = next
    if (rest.allowLocal && !db.user.isAdmin) {
      if (!old?.allowLocal) throw new Fail(403, 'forbidden')
      if (['host', 'port', 'url'].some((k) => rest[k] !== old[k])) delete rest.allowLocal
    }
    if (kind === 'watch' || kind === 'escl' || kind === 'upload' || kind === 'import') return rest
    if (kind !== 'smtp') return { ...rest, hasPassword: Boolean(password) || old?.hasPassword === true }
    if (typeof password === 'string' && password && password.length < 12) throw new Fail(422, 'unprocessable', { password: 'too_short' })
    const made = generatePassword === true || (!old && password === undefined)
    const hasPassword = made || (password === undefined ? old?.hasPassword === true : Boolean(password))
    if (rest.address !== old?.address) rest.address = String(rest.address).replace(/(-[a-z2-9]{6})?@/, `-${letters(6)}@`)
    const senders = Array.isArray(rest.allowedSenders) ? rest.allowedSenders : []
    if (!hasPassword && !senders.length) throw new Fail(422, 'unprocessable', { password: 'required' })
    return { ...rest, ...SMTP, username: rest.address, hasPassword }
  }

  /** Somebody types it on the little keyboard of a printer. */
  function letters(n: number) {
    return Array.from({ length: n }, () => 'abcdefghjkmnpqrstuvwxyz23456789'[Math.floor(Math.random() * 31)]).join('')
  }

  /** The answer to the request that had a password made is the only one that names it. */
  function once(c: T.Channel, asked?: T.Channel['config']): T.Channel {
    const made = c.kind === 'smtp' && asked && (asked.generatePassword === true || (asked.password === undefined && !asked.hasPassword && c.config.hasPassword === true && c.lastOkAt === null))
    return made ? { ...c, config: { ...c.config, password: letters(16) } } : c
  }

  function crud<X extends { id: string; tenantId: string; name: string }>(name: string, items: () => X[], make: (b: Record<string, unknown>) => X): [string, Handler][] {
    return [
      [`GET /${name}`, ({ url }) => list(items().filter((x) => !url.searchParams.get('tenant') || x.tenantId === url.searchParams.get('tenant')))],
      [`POST /${name}`, async ({ body }) => {
        const b = await body<Record<string, unknown>>()
        if (!String(b.name ?? '').trim()) throw new Fail(422, 'unprocessable', { name: 'required' })
        const x = make(b)
        items().push(x)
        return x
      }],
      [`PATCH /${name}/:id`, async ({ p, body }) => Object.assign(by(items(), p.id), await body<Partial<X>>())],
      [`DELETE /${name}/:id`, ({ p }) => drop(items(), p.id)],
    ]
  }

  const compiled = routes.map(([key, handler]) => {
    const [method = '', path = ''] = key.split(' ')
    return { method, handler, pattern: new RegExp('^' + path.replace(/:(\w+)/g, '(?<$1>[^/]+)') + '$') }
  })

  async function handle(req: Request): Promise<Response> {
    const url = new URL(req.url)
    // Somebody who still has to be let in: /__mock/waiting?on=true. Groups of the sign-on service: ?approved=<name>&ai=<name>
    if (url.pathname === '/__mock/waiting') {
      const q = url.searchParams
      db.waiting = q.get('on') === 'true'
      db.access = { ...db.access, approvedGroup: q.get('approved') ?? '', aiGroup: q.get('ai') ?? '' }
      for (const u of db.adminUsers) if (!u.isAdmin && u.hasOidc) u.byGroup = db.access.approvedGroup !== ''
      return new Response(null, { status: 204 })
    }
    // A server without a receiver for mail: /__mock/mail?on=false
    if (url.pathname === '/__mock/mail') {
      receivesMail = url.searchParams.get('on') !== 'false'
      return new Response(null, { status: 204 })
    }
    // A server without a backup: /__mock/backup?on=false
    if (url.pathname === '/__mock/backup') {
      if (url.searchParams.get('on') === 'false') db.backup = emptyBackup()
      return new Response(null, { status: 204 })
    }
    if (url.pathname === '/__mock/reset') {
      receivesMail = true
      reset()
      return new Response(null, { status: 204 })
    }
    const path = url.pathname.replace(/^\/api\/v1/, '')
    try {
      for (const { method, pattern, handler } of compiled) {
        const m = method === req.method ? pattern.exec(path) : null
        if (!m) continue
        if (!db.signedIn && !path.startsWith('/auth/')) throw new Fail(401, 'unauthorized')
        if (db.waiting && !path.startsWith('/auth/')) throw new Fail(403, 'approval_pending')
        if (latency && !path.includes('/content/')) await new Promise((r) => setTimeout(r, latency))
        const result = await handler({ req, url, p: { ...m.groups }, body: async <B>() => (await req.json().catch(() => ({}))) as B })
        if (result instanceof Response) return result
        return result === undefined ? new Response(null, { status: 204 }) : Response.json(result)
      }
      throw new Fail(404, 'not_found')
    } catch (err) {
      const f = err instanceof Fail ? err : new Fail(500, 'internal')
      if (!(err instanceof Fail)) console.error('[mock]', req.method, path, err)
      return Response.json({ error: { code: f.code, message: f.code, ...(f.fields ? { fields: f.fields } : {}) } }, { status: f.status })
    }
  }

  function reset() {
    timers.forEach(clearTimeout)
    timers.clear()
    filings.clear()
    sheets.clear()
    db = createDb()
  }

  /** For tests that need more found stacks than the one of the seed. */
  const stacks = () => db.stacks
  const duplicates = () => db.duplicates
  const backup = () => db.backup
  return { handle, reset, stacks, duplicates, backup }
}

function stream(signal: AbortSignal, start: (send: (event: string, data: unknown) => void, close: () => void) => () => void): Response {
  const enc = new TextEncoder()
  let stop = () => {}
  const body = new ReadableStream<Uint8Array>({
    start(ctl) {
      let open = true
      const close = () => {
        if (!open) return
        open = false
        stop()
        ctl.close()
      }
      signal.addEventListener('abort', close)
      stop = start((event, data) => {
        if (open) ctl.enqueue(enc.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`))
      }, close)
    },
    cancel: () => stop(),
  })
  return new Response(body, { headers: { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' } })
}

function bytes(req: Request, data: Uint8Array<ArrayBuffer>, type: string): Response {
  const headers = { 'Content-Type': type, 'Accept-Ranges': 'bytes', 'Cache-Control': 'private, no-cache' }
  const m = /^bytes=(\d+)-(\d*)$/.exec(req.headers.get('Range') ?? '')
  if (!m) return new Response(data, { headers: { ...headers, 'Content-Length': String(data.length) } })
  const from = Number(m[1])
  const to = Math.min(m[2] ? Number(m[2]) : data.length - 1, data.length - 1)
  return new Response(data.slice(from, to + 1), { status: 206, headers: { ...headers, 'Content-Length': String(to - from + 1), 'Content-Range': `bytes ${from}-${to}/${data.length}` } })
}

/** Lists carry less than the detail route, as on the server. */
function summary({ suggestions: _s, files: _f, links: _l, shares: _h, history: _y, madeOf: _m, partOf: _p, duplicates: _c, ...d }: T.DocumentDetail): T.Document {
  return sent(d)
}

/** Tags of a document come without their number of documents. */
function sent<D extends T.Document>(d: D): D {
  const bare = ({ documentCount: _n, ...t }: T.Tag): T.Tag => t
  return { ...d, tags: d.tags.map(bare), suggestedTags: d.suggestedTags.map(bare) }
}

function mark(line: string, terms: string[]): string {
  const safe = line.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')
  const pattern = terms.map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')
  return pattern ? safe.replace(new RegExp(`(${pattern})`, 'gi'), '<mark>$1</mark>') : safe
}
