import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useMockServer } from '@/test/mock-server'
import { api, ApiError, toQuery } from './client'
import type { ChatMessage, FireflySuggestion } from './types'

beforeEach(() => void useMockServer())

describe('toQuery', () => {
  it('skips empty values and repeats arrays', () => {
    expect(toQuery({ q: 'a b', tag: ['x', 'y'], from: undefined, to: '', own: false, limit: 0 })).toBe('?q=a+b&tag=x&tag=y&own=false&limit=0')
    expect(toQuery({})).toBe('')
  })
})

describe('errors', () => {
  it('carries code and fields', async () => {
    const err = await api.tenants.create({ kind: 'business', name: ' ', color: '#000' }).catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 422, code: 'unprocessable', fields: { name: 'required' } })
  })
  it('reports a failed connection as offline', async () => {
    vi.stubGlobal('fetch', () => Promise.reject(new TypeError('failed')))
    await expect(api.me.get()).rejects.toMatchObject({ code: 'offline', status: 0 })
  })
  it('takes an answer of a proxy for no connection', async () => {
    vi.stubGlobal('fetch', () => Promise.resolve(new Response('<html>', { status: 502 })))
    await expect(api.me.get()).rejects.toMatchObject({ code: 'offline', status: 502 })
  })
  it('gives up on a change that gets no answer, but never on a file or on what takes its time', async () => {
    const limits: (AbortSignal | undefined)[] = []
    vi.stubGlobal('fetch', (_: string, init: RequestInit) => {
      limits.push(init.signal ?? undefined)
      return Promise.reject(new DOMException('', 'TimeoutError'))
    })
    const doc = '00000000-0000-4000-8000-000000000001'
    for (const change of [() => api.documents.file(doc), () => api.documents.update(doc, { title: 'x' }), () => api.documents.setFacts(doc, []), () => api.documents.remove(doc), () => api.me.update({ theme: 'dark' }), () => api.firefly.accept(doc), () => api.firefly.dismiss(doc), () => api.channels.update(doc, { enabled: false })]) {
      await expect(change()).rejects.toMatchObject({ code: 'offline' })
    }
    expect(limits.every(Boolean)).toBe(true)
    limits.length = 0
    for (const slow of [() => api.documents.upload(new FormData()), () => api.documents.merge([doc]), () => api.documents.pages(doc, [])]) await slow().catch(() => undefined)
    expect(limits).toEqual([undefined, undefined, undefined])
  })
  it('keeps unknown codes out of the translations', () => {
    expect(new ApiError(418, 'teapot', '').code).toBe('unknown')
  })
})

describe('requests that outlive the page', () => {
  it('are small changes only: no reads, large texts or files', async () => {
    const sent: (boolean | undefined)[] = []
    vi.stubGlobal('fetch', (_: string, init: RequestInit) => {
      sent.push(init.keepalive)
      return Promise.resolve(new Response(null, { status: 204 }))
    })
    await api.documents.file('1')
    await api.documents.update('1', { title: 'Miete' })
    await api.documents.update('1', { title: 'x'.repeat(70_000) })
    await api.me.get()
    expect(sent).toEqual([true, true, false, false])
  })
})

describe('mock backend', () => {
  it('answers every read of the contract', async () => {
    const me = await api.me.get()
    const tenant = me.user.personalTenantId
    const [doc] = (await api.documents.list({ status: 'inbox' })).items
    const [chat] = (await api.chats.list()).items
    await Promise.all([
      api.auth.config(), api.tenants.list(), api.tenants.get(tenant), api.directory(), api.documents.get(doc.id), api.documents.text(doc.id), api.handovers.list(),
      api.tags.list({ tenant }), api.correspondents.list({ tenant }), api.categories.list({ tenant }), api.shares.list(), api.channels.list(), api.pdfPasswords.list(),
      api.search.run({ q: 'Strom' }), api.search.quick('strom'), api.chats.get(chat.id), api.deadlines.list(), api.calendarToken.get(), api.stats(), api.tips.list(),
      api.jobs.list(), api.webhooks.list(), api.firefly.get(tenant), api.firefly.suggestions({ tenant }), api.exports.list(), api.admin.users(), api.admin.status(), api.apiTokens.list(),
    ])
  })

  it('answers every write of the contract', async () => {
    const { user } = await api.me.get()
    const tenantId = user.personalTenantId
    const docs = (await api.documents.list({ status: 'filed', tenant: tenantId })).items
    const [a, b, c] = docs.map((d) => d.id) as [string, string, string]
    const { tenants } = await api.directory()
    const group = tenants.find((t) => t.kind === 'virtual')!.id
    const business = tenants.find((t) => t.kind === 'business')!.id

    await api.me.update({ theme: 'dark' })
    const created = await api.tenants.create({ kind: 'virtual', name: 'Chor', color: '#123456' })
    await api.tenants.update(created.id, { name: 'Chorgruppe' })
    const [person] = (await api.directory()).users
    await api.tenants.addMember(created.id, { userId: person.id, role: 'viewer' })
    await api.tenants.updateMember(created.id, person.id, { role: 'editor' })
    await api.tenants.removeMember(created.id, person.id)
    await api.tenants.remove(created.id)
    const [invitation] = (await api.me.get()).invitations
    await api.invitations.accept(invitation.id)

    await api.documents.update(a, { title: 'Neu', docDate: null })
    await api.documents.setFacts(a, [{ key: 'gross', type: 'money', value: '1.00', currency: 'EUR' }])
    await api.documents.pages(docs.find((d) => d.pageCount > 1)!.id, [{ page: 1, rotate: 90 }])
    await api.documents.split(a, [[1, 1], [2, 2]])
    await api.documents.merge([a, b])
    await api.documents.bulk({ ids: [a, b], action: 'reprocess' })
    const link = await api.documents.addLink(a, { kind: 'url', url: 'https://example.org' })
    await api.documents.removeLink(a, link.id)
    const share = await api.shares.create({ subject: 'document', subjectId: a, targetTenantId: group, permission: 'read' })
    expect(await api.shares.update(share.id, { permission: 'edit' })).toMatchObject({ permission: 'edit' })
    await api.shares.remove(share.id)
    await api.handovers.withdraw((await api.documents.handover(b, business)).id)
    await api.documents.move(b, business)
    await api.documents.reprocess(b)
    await api.documents.file(b)
    await api.documents.remove(c)
    await api.documents.restore(c)
    await api.documents.remove(c)
    await api.documents.remove(c, true)
    await expect(api.documents.get(c)).rejects.toMatchObject({ code: 'not_found' })

    for (const kind of ['tags', 'correspondents'] as const) {
      const x = await api[kind].create({ tenantId, name: 'Eins' })
      const y = await api[kind].create({ tenantId, name: 'Zwei' })
      await api[kind].update(x.id, { name: 'Drei' })
      await api[kind].merge(x.id, y.id)
      await api[kind].remove(y.id)
    }
    const category = await api.categories.create({ tenantId, name: 'Garten' })
    await api.categories.update(category.id, { name: 'Hof' })
    await api.categories.merge(category.id, (await api.categories.list({ tenant: tenantId })).items[0].id)
    const channel = await api.channels.create({ tenantId, kind: 'watch', name: 'Ordner', enabled: true, aiPolicy: 'none', defaultTagIds: [], autoFile: 'off', config: {} })
    await api.channels.update(channel.id, { enabled: false })
    expect(await api.channels.test(channel.id)).toMatchObject({ ok: true })
    await api.channels.scan(channel.id, { source: 'adf', color: true, duplex: false })
    await api.channels.remove(channel.id)
    await api.pdfPasswords.remove((await api.pdfPasswords.create({ tenantId, label: 'x', password: 'y' })).id)
    const reminder = await api.deadlines.create({ documentId: a, date: '2030-01-01', note: 'x' })
    await api.deadlines.update(reminder.id, { done: true, date: '2030-02-01', note: 'y' })
    await api.deadlines.remove(reminder.id)
    const derived = (await api.deadlines.list()).items.find((d) => d.kind !== 'reminder')!
    await expect(api.deadlines.remove(derived.id)).rejects.toMatchObject({ code: 'conflict' })
    await api.calendarToken.renew()
    await api.tips.dismiss('deadlines_week')
    await api.jobs.retry((await api.jobs.list({ state: 'dead' })).items[0].id)
    await api.push.subscribe({})
    await api.push.unsubscribe({})
    expect((await api.webhooks.create({ tenantId, url: 'https://example.org' })).secret).toBeTruthy()
    await api.webhooks.remove((await api.webhooks.list()).items[0].id)
    const [match, , other] = (await api.firefly.suggestions({ tenant: tenantId })).items as [FireflySuggestion, unknown, FireflySuggestion]
    await api.firefly.accept(match.id)
    expect((await api.firefly.suggestions({ document: match.documentId })).items).toEqual([])
    expect((await api.documents.get(match.documentId)).links).toContainEqual(expect.objectContaining({ kind: 'firefly', url: match.url }))
    await api.firefly.dismiss(other.id)
    await api.firefly.set(tenantId, { baseUrl: 'https://example.org', enabled: true, token: 't' })
    await api.exports.create({ tenantId, format: 'tar' })
    const admin = await api.admin.createUser({ name: 'N', email: 'n@example.org' })
    await api.admin.updateUser(admin.id, { disabled: true })
    await api.apiTokens.remove((await api.apiTokens.create({ name: 'x' })).id)
    const chat = await api.chats.create({ title: 'x' })
    await api.chats.update(chat.id, { title: 'y' })
    await api.chats.remove(chat.id)
    await api.auth.logout()
    await expect(api.me.get()).rejects.toMatchObject({ code: 'unauthorized' })
  })

  it('pages search results and can leave periods alone', async () => {
    const all = await api.search.run({ q: 'Rechnung', limit: 200 })
    const first = await api.search.run({ q: 'Rechnung', limit: 3 })
    const second = await api.search.run({ q: 'Rechnung', limit: 3, cursor: first.nextCursor! })
    expect([...first.items, ...second.items].map((h) => h.document.id)).toEqual(all.items.slice(0, 6).map((h) => h.document.id))
    expect([first.total, second.total]).toEqual([all.total, all.total])
    expect(all.nextCursor).toBeNull()
    const year = await api.search.run({ q: 'Rechnung letztes Jahr' })
    expect(year.interpreted.periodText).toBe('letztes Jahr')
    expect((await api.search.run({ q: 'Rechnung letztes Jahr', noPeriod: 1 })).total).toBeGreaterThan(year.total)
  })

  it('filters, sorts and pages documents', async () => {
    const all = await api.documents.list({ limit: 200 })
    const first = await api.documents.list({ limit: 10 })
    expect(first.items).toHaveLength(10)
    expect(first.total).toBe(all.items.length)
    const second = await api.documents.list({ limit: 10, cursor: first.nextCursor! })
    expect(second.items[0].id).toBe(all.items[10].id)
    expect((await api.documents.list({ shared: 'with_me' })).items.every((d) => !d.access.owner)).toBe(true)
    expect((await api.documents.list({ ai: 'none' })).items.every((d) => d.aiPolicy === 'none')).toBe(true)
  })
})

describe('chat stream', () => {
  it('delivers the parts in order and never cites documents without AI', async () => {
    const chat = await api.chats.create({ mode: 'ask' })
    const order: string[] = []
    let text = ''
    let message: ChatMessage | undefined
    await api.chats.send(chat.id, 'Erinnere mich an die Stromrechnung', {
      onTool: () => order.push('tool'),
      onDelta: (t) => (text += t),
      onCitations: () => order.push('citations'),
      onAction: () => order.push('action'),
      onDone: (m) => {
        order.push('done')
        message = m
      },
    })
    expect(order).toEqual(['tool', 'tool', 'action', 'citations', 'done'])
    expect(message?.content).toBe(text)
    const cited = await Promise.all(message!.citations.map((c) => api.documents.get(c.documentId)))
    expect(cited.every((d) => d.aiPolicy !== 'none')).toBe(true)
  })

  it('reports a stream that ends early', async () => {
    vi.stubGlobal('fetch', () => Promise.resolve(new Response('event: delta\ndata: {"text":"Hal"}\n\n')))
    await expect(api.chats.send('x', 'y', {})).rejects.toMatchObject({ code: 'offline' })
  })
})
