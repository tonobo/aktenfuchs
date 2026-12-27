import type { Document, DocumentPatch, Fact, FactInput, Me, Tag, Category, Tenant } from '@/api'

/** Below this the interface asks people to look at a recognised value. */
const SURE = 0.75
export const isUnsure = (f: Pick<Fact, 'source' | 'confidence'>) => f.source !== 'user' && f.source !== 'einvoice' && f.confidence < SURE

/**
 * Reads an amount the way people type it, "1.234,50 €" as well as "1,234.50", and
 * returns the decimal string of the API. Null when it is no amount.
 * It never goes through a floating point number.
 */
export function parseAmount(input: string): string | null {
  const s = input.replace(/[\s\u00a0'’€$£]|EUR/gi, '').replace(/[−–]/, '-')
  if (!/^-?\d[\d.,]*$/.test(s)) return null
  const last = Math.max(s.lastIndexOf(','), s.lastIndexOf('.'))
  let whole = s
  let cents = ''
  if (last >= 0) {
    const tail = s.slice(last + 1)
    const separators = s.replace(/[^.,]/g, '')
    // "1.234" and "1.234.567" are thousands; "12,5", "12,50" and "1.234,567" have decimals.
    const mixed = separators.includes(',') && separators.includes('.')
    if (mixed || (separators.length === 1 && tail.length !== 3)) {
      whole = s.slice(0, last)
      cents = tail
    }
  }
  if (cents.length > 2 || (/[.,]/.test(whole) && !/^-?\d{1,3}([.,]\d{3})+$/.test(whole))) return null
  const digits = whole.replace(/[.,]/g, '').replace(/^(-?)0+(?=\d)/, '$1')
  return `${digits}.${cents.padEnd(2, '0')}`
}

/** "1234.50" for an input field: "1234,50" in German. */
export const amountInput = (value: string, lang: string) => (lang.startsWith('en') ? value : value.replace('.', ','))

/** What an amount is. Only an expense counts as spent, and so does what nobody has said anything about. */
export const AMOUNT_KINDS = ['cost', 'financed', 'offer', 'loan', 'income', 'other'] as const
export const amountKind = (doc: Pick<Document, 'facts'>) => AMOUNT_KINDS.find((k) => k === doc.facts.find((f) => f.key === 'amount_kind')?.value) ?? 'cost'
export const hasAmount = (doc: Pick<Document, 'facts'>) => doc.facts.some((f) => f.key === 'gross' || f.key === 'net')

/** The whole set for `PUT /facts` with one value set, added or (null) removed. */
export function withFact(facts: Fact[], key: string, type: Fact['type'], value: string | null, currency?: string): FactInput[] {
  const rest = facts.map(toInput)
  const at = rest.findIndex((f) => f.key === key)
  if (value === null) return rest.filter((f) => f.key !== key)
  const next: FactInput = { key, type, value, ...(type === 'money' ? { currency: currency ?? facts[at]?.currency ?? 'EUR' } : {}) }
  return at < 0 ? [...rest, next] : rest.map((f, i) => (i === at ? next : f))
}
/** What is in the document once a change from `was` to `next` is made: values that were not touched stay as they are now. */
export function mergeFacts(now: Fact[], next: FactInput[], was: FactInput[]): Fact[] {
  const same = (a: FactInput | undefined, b: FactInput) => a?.type === b.type && a.value === b.value && (a.currency ?? '') === (b.currency ?? '')
  const kept = now.flatMap((f) => {
    const wanted = next.find((x) => x.key === f.key)
    const seen = was.find((x) => x.key === f.key)
    if (!wanted) return seen ? [] : [f]
    return (seen && same(seen, wanted)) || same(f, wanted) ? [f] : [{ ...wanted, id: f.id, source: 'user' as const, confidence: 1 }]
  })
  const added = next.filter((x) => !now.some((f) => f.key === x.key) && !was.some((w) => w.key === x.key && same(w, x)))
  return [...kept, ...added.map((x) => ({ ...x, id: `new-${x.key}`, source: 'user' as const, confidence: 1 }))]
}
export const toInput = ({ key, type, value, currency }: FactInput): FactInput => ({ key, type, value, ...(currency ? { currency } : {}) })

/**
 * Whose tags and categories an edit uses. On a document shared with the user these are
 * their own, visible only to them: those of the business it was shared with, else personal.
 */
export function editingTenant(doc: Pick<Document, 'tenantId' | 'access'>, me: Me): string {
  if (doc.access.owner) return doc.tenantId
  const business = me.tenants.find((t) => t.kind === 'business' && t.role !== 'viewer' && doc.access.sharedVia.some((s) => s.targetTenantId === t.id))
  return business?.id ?? me.user.personalTenantId
}

/** What the document will look like once the server has accepted the patch. */
export function applyPatch<D extends Document>(doc: D, patch: DocumentPatch, known: { tags: Tag[]; categories: Category[] }): D {
  const next = { ...doc }
  if (patch.title !== undefined) next.title = patch.title
  if (patch.docDate !== undefined) next.docDate = patch.docDate
  if (patch.lang !== undefined) next.lang = patch.lang
  if (patch.aiPolicy !== undefined) next.aiPolicy = patch.aiPolicy
  if (patch.correspondentName !== undefined) next.correspondent = patch.correspondentName ? { id: null, name: patch.correspondentName } : null
  if (patch.categoryId !== undefined) {
    const c = known.categories.find((x) => x.id === patch.categoryId)
    next.category = c ? { id: c.id, name: c.name, key: c.key } : null
  }
  if (patch.suggestedTagIds) next.suggestedTags = doc.suggestedTags.filter((t) => patch.suggestedTagIds?.includes(t.id))
  if (patch.tagIds) {
    const all = new Map([...known.tags, ...doc.suggestedTags, ...doc.tags].map((t) => [t.id, t]))
    const kept = doc.access.owner ? [] : doc.tags.filter((t) => t.tenantId === doc.tenantId)
    next.tags = [...kept, ...patch.tagIds.flatMap((id) => all.get(id) ?? [])]
    next.suggestedTags = next.suggestedTags.filter((t) => !patch.tagIds?.includes(t.id))
  }
  if (patch.addTagIds || patch.removeTagIds) {
    const { addTagIds: add = [], removeTagIds: remove = [] } = patch
    const all = new Map([...known.tags, ...doc.suggestedTags, ...doc.tags].map((t) => [t.id, t]))
    const goes = (t: Tag) => remove.includes(t.id) || add.includes(t.id)
    next.tags = [...next.tags.filter((t) => !remove.includes(t.id)), ...add.flatMap((id) => (next.tags.some((t) => t.id === id) ? [] : (all.get(id) ?? [])))]
    next.suggestedTags = next.suggestedTags.filter((t) => !goes(t))
  }
  return next
}

/** What the page shows of the values that a patch changes, so that a newer value of somebody else is not overwritten. */
export function shownOf(doc: Document, patch: DocumentPatch): DocumentPatch['was'] {
  return {
    ...(patch.title !== undefined && { title: doc.title }),
    ...(patch.docDate !== undefined && { docDate: doc.docDate }),
    ...(patch.correspondentName !== undefined && { correspondentName: doc.correspondent?.name ?? null }),
    ...(patch.categoryId !== undefined && { categoryId: doc.category?.id ?? null }),
  }
}

export type Audience = {
  /** Tenants whose member lists the user cannot see have none. */
  people: string[]
  /** Invited, but without access until they accept. */
  pending: string[]
}

/** Who gets to see something that is shared with a tenant, as far as the user may know. */
export function audienceOf(target: { id: string; name: string; kind: Tenant['kind'] }, tenants: Tenant[]): Audience {
  const members = tenants.find((t) => t.id === target.id)?.members ?? []
  if (!members.length) return { people: target.kind === 'person' ? [target.name] : [], pending: [] }
  return { people: members.filter((m) => !m.pending).map((m) => m.name), pending: members.filter((m) => m.pending).map((m) => m.name) }
}

/** Addresses come from mails too, so nothing but the web and mail may be opened. */
export function safeUrl(url: string | undefined): string | null {
  try {
    const u = new URL(url ?? '')
    return ['http:', 'https:', 'mailto:'].includes(u.protocol) ? u.href : null
  } catch {
    return null
  }
}
