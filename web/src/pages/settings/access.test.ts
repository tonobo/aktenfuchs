import { expect, it } from 'vitest'
import type { Share, Tenant } from '@/api'
import { accessRows, groupShares } from './access'

const tenant: Tenant = {
  id: 'a', kind: 'person', name: 'Ada', color: '', role: 'admin', hasLogin: true, aiPolicyDefault: 'standard',
  members: [{ userId: '1', name: 'Ada', email: '', role: 'admin', pending: false }, { userId: '2', name: 'Bo', email: '', role: 'viewer', pending: true }],
}
const share = (subject: Share['subject'], subjectName: string, targetTenantId: string, ownerTenantId = 'a'): Share => ({
  id: subjectName, subject, subjectId: subjectName, subjectName, ownerTenantId, targetTenantId, targetName: targetTenantId, targetKind: 'virtual', permission: 'read', createdAt: '2026-01-01T00:00:00Z',
})

it('counts pending members as people without access and sums shares per target', () => {
  const rows = accessRows([tenant], [share('document', 'd1', 'x'), share('document', 'd2', 'x'), share('tag', 'Haus', 'x'), share('channel', 'Post', 'y'), share('document', 'd3', 'x', 'other')])
  expect(rows[0]?.all).toEqual(['Ada'])
  expect(rows[0]?.some).toEqual([
    { targetId: 'x', name: 'x', documents: 2, tags: ['Haus'], channels: [] },
    { targetId: 'y', name: 'y', documents: 0, tags: [], channels: ['Post'] },
  ])
})

it('lists automatic shares before single documents', () => {
  const [group] = groupShares([share('document', 'd', 'x'), share('tag', 't', 'x'), share('channel', 'c', 'x')], (s) => ({ id: s.targetTenantId, name: s.targetName }))
  expect(group?.items.map((s) => s.subject)).toEqual(['channel', 'tag', 'document'])
})
