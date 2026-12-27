import { expect, it } from 'vitest'
import type { Fact, FactInput } from '@/api'
import { createDb } from '../../../mock/seed.ts'
import { applyPatch, audienceOf, editingTenant, mergeFacts, parseAmount, withFact } from './values'

it.each([
  ['89,90', '89.90'], ['89.9', '89.90'], ['1.234,50 €', '1234.50'], ['1,234.50', '1234.50'], ['1.234', '1234.00'], ['1.234.567', '1234567.00'],
  ['12', '12.00'], ['-5,00', '-5.00'], ['007,10', '7.10'], ['0,5', '0.50'], ['99999999999999999,99', '99999999999999999.99'],
  ['', null], ['abc', null], ['1,2,3', null], ['12,3456', null], ['1.23.456', null],
])('reads the amount %j as %j', (input, expected) => expect(parseAmount(input)).toBe(expected))

it('changes one fact and keeps the others', () => {
  const facts: Fact[] = [
    { id: '1', key: 'gross', type: 'money', value: '89.90', currency: 'CHF', source: 'ai', confidence: 0.9 },
    { id: '2', key: 'invoice_number', type: 'text', value: 'A-1', source: 'ai', confidence: 0.9 },
  ]
  expect(withFact(facts, 'gross', 'money', '90.00')).toEqual([
    { key: 'gross', type: 'money', value: '90.00', currency: 'CHF' },
    { key: 'invoice_number', type: 'text', value: 'A-1' },
  ])
  expect(withFact(facts, 'gross', 'money', null)).toEqual([{ key: 'invoice_number', type: 'text', value: 'A-1' }])
  expect(withFact(facts, 'due_date', 'date', '2026-01-02')).toHaveLength(3)
})

it('keeps the tags of the owner when a recipient sets their own', () => {
  const db = createDb()
  const doc = structuredClone(db.documents.find((d) => !d.access.owner && d.access.sharedVia.length))
  if (!doc) throw new Error('no shared document in the seed')
  const mine = db.tags.filter((t) => t.tenantId === db.user.personalTenantId)
  doc.tags = [{ id: 'theirs', tenantId: doc.tenantId, name: 'Reise', color: '#000', parentId: null }]
  expect(applyPatch(doc, { tagIds: [mine[0].id] }, { tags: mine, categories: [] }).tags.map((t) => t.id)).toEqual(['theirs', mine[0].id])
  expect(editingTenant(doc, { user: db.user, tenants: db.tenants, inboxCount: 0, waitingAccounts: 0, signIn: null, invitations: [], restoredTo: null, restoredOff: [], features: { ai: true, ocr: true, push: false, scan: false, mail: true, connect: true } })).toBe(db.user.personalTenantId)
})

it('names the people behind a group, and who has not accepted yet', () => {
  const db = createDb()
  const parents = db.tenants.find((t) => t.kind === 'virtual')
  if (!parents) throw new Error('no group in the seed')
  expect(audienceOf(parents, db.tenants)).toEqual({ people: ['Mara Winterfeld', 'Jannis Winterfeld'], pending: ['Greta Sommer'] })
  expect(audienceOf({ id: 'x', name: 'Jannis', kind: 'person' }, db.tenants)).toEqual({ people: ['Jannis'], pending: [] })
  expect(audienceOf({ id: 'x', name: 'Verein', kind: 'business' }, db.tenants).people).toEqual([])
})

it('merges facts like the server: only what was touched changes', () => {
  const now = [{ id: 'a', key: 'gross', type: 'money', value: '13.00', currency: 'EUR', source: 'ai', confidence: 0.9 }, { id: 'b', key: 'new', type: 'text', value: 'x', source: 'ai', confidence: 0.9 }] satisfies Fact[]
  const was: FactInput[] = [{ key: 'gross', type: 'money', value: '12.00', currency: 'EUR' }, { key: 'gone', type: 'text', value: 'y' }]
  expect(mergeFacts(now, [...was, { key: 'due_date', type: 'date', value: '2099-01-01' }], was).map((f) => `${f.id}=${f.value}`)).toEqual(['a=13.00', 'b=x', 'new-due_date=2099-01-01'])
  expect(mergeFacts(now, [], was).map((f) => f.key)).toEqual(['new'])
})
