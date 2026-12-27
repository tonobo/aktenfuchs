import type { Share, Tenant } from '@/api'

export type SharedTo = { targetId: string; name: string; documents: number; tags: string[]; channels: string[] }
export type AccessRow = {
  tenant: Tenant
  /** Members who see everything of this owner, or everything shared with this group. */
  all: string[]
  /** Who sees parts of it. */
  some: SharedTo[]
}

/** Answers "who sees what" from members and shares, one row per owner or group. */
export function accessRows(tenants: readonly Tenant[], shares: readonly Share[]): AccessRow[] {
  return tenants.map((tenant) => {
    const some = new Map<string, SharedTo>()
    for (const s of shares) {
      if (s.ownerTenantId !== tenant.id) continue
      const to = some.get(s.targetTenantId) ?? { targetId: s.targetTenantId, name: s.targetName, documents: 0, tags: [], channels: [] }
      if (s.subject === 'document') to.documents++
      else if (s.subject === 'tag') to.tags.push(s.subjectName)
      else to.channels.push(s.subjectName)
      some.set(s.targetTenantId, to)
    }
    return { tenant, all: (tenant.members ?? []).filter((m) => !m.pending).map((m) => m.name), some: [...some.values()] }
  })
}

export type ShareGroup = { id: string; name: string; items: Share[] }
/** Shares in one direction, grouped by who is on the other side. */
export function groupShares(shares: readonly Share[], other: (s: Share) => { id: string; name: string }): ShareGroup[] {
  const groups = new Map<string, ShareGroup>()
  const order = { channel: 0, tag: 1, document: 2 }
  for (const s of shares) {
    const { id, name } = other(s)
    const g = groups.get(id) ?? { id, name, items: [] }
    g.items.push(s)
    groups.set(id, g)
  }
  for (const g of groups.values()) g.items.sort((a, b) => order[a.subject] - order[b.subject] || b.createdAt.localeCompare(a.createdAt))
  return [...groups.values()].sort((a, b) => a.name.localeCompare(b.name))
}
