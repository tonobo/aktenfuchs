import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { groupBy } from '@/lib/group'
import { api, keys, queries, type BulkRequest, type BulkResult, type Document, type Share, type Tag } from '@/api'
import { refreshDocuments } from '@/app/documents'
import { useMe, useWritableTenants } from '@/app/session'
import { toast, toastError, toastUndo } from '@/ui'

/** Few enough for one quick request each, so that a large selection does not run into a timeout. */
const BATCH = 100
const AT_ONCE = 4

async function run(ids: readonly string[], request: Omit<BulkRequest, 'ids'>): Promise<Required<BulkResult>> {
  const result: Required<BulkResult> = { ok: [], failed: [], shareIds: [] }
  for (let i = 0; i < ids.length; i += BATCH) {
    const part = await api.documents.bulk({ ...request, ids: ids.slice(i, i + BATCH) })
    result.ok.push(...part.ok)
    result.failed.push(...part.failed)
    result.shareIds.push(...(part.shareIds ?? []))
  }
  return result
}

const same = (a: string, b: string) => a.trim().toLowerCase() === b.trim().toLowerCase()

/** Which of the chosen documents each action is allowed for. The server has the last word. */
export function allowed(docs: readonly Document[], writable: ReadonlySet<string>) {
  const own = docs.filter((d) => d.access.owner && writable.has(d.tenantId))
  return { own, mergeable: own.length > 1 && own.every((d) => d.tenantId === own[0]?.tenantId && d.pageCount > 0) }
}

/**
 * Bulk actions with undo. Undo only touches what the action really changed:
 * a document that had the tag before keeps it.
 */
export function useBulk(onDone: () => void) {
  const client = useQueryClient()
  const { t } = useTranslation('archive')
  const { user, tenants } = useMe()
  const noAi = (id: string) => tenants.find((x) => x.id === id)?.aiPolicyDefault === 'none'
  const writable = new Set(useWritableTenants().map((x) => x.id))
  const [busy, setBusy] = useState(false)

  const refresh = (docs: readonly Document[]) => {
    void refreshDocuments(client, docs.map((d) => d.id))
    for (const queryKey of [keys.search(), keys.tags(), keys.shares(), keys.stats(), keys.me()]) void client.invalidateQueries({ queryKey })
  }
  /** Runs the action, says what happened and offers the way back. `act` returns how to undo it. */
  async function perform(docs: readonly Document[], act: () => Promise<{ ok: number; failed: number; title: (count: number) => string; undo?: () => Promise<unknown> }>) {
    setBusy(true)
    try {
      const { ok, failed, title, undo } = await act()
      if (failed) toast({ title: t('domain:actions.failed', { count: failed }), tone: 'error' })
      if (ok && undo) toastUndo(title(ok), () => void undo().catch(toastError).finally(() => refresh(docs)))
      else if (ok) toast({ title: title(ok), tone: 'success' })
      onDone()
    } catch (err) {
      toastError(err)
    } finally {
      setBusy(false)
      refresh(docs)
    }
  }

  /** Own tags for own documents; on shared ones people put tags of their own archive. */
  const tagOwner = (d: Document) => (writable.has(d.tenantId) ? d.tenantId : user.personalTenantId)

  return {
    busy,
    writable,
    tagOwners: (docs: readonly Document[]) => new Set(docs.map(tagOwner)),

    addTag: (docs: readonly Document[], name: string) =>
      perform(docs, async () => {
        const known = (await client.fetchQuery({ ...queries.tags(), staleTime: 0 })).items
        const done: { tag: Tag; ids: string[]; created: boolean }[] = []
        let ok = 0
        let failed = 0
        for (const [tenantId, group] of groupBy(docs, tagOwner)) {
          const found = known.find((x) => x.tenantId === tenantId && same(x.name, name))
          const tag = found ?? (await api.tags.create({ tenantId, name: name.trim() }))
          const fresh = group.filter((d) => !d.tags.some((x) => x.id === tag.id)).map((d) => d.id)
          const r = await run(fresh, { action: 'addTags', tagIds: [tag.id] })
          done.push({ tag, ids: r.ok, created: !found })
          ok += r.ok.length + group.length - fresh.length
          failed += r.failed.length
        }
        return {
          ok, failed,
          title: (count) => t('bulk.tagged', { count, name }),
          undo: async () => {
            for (const { tag, ids, created } of done) {
              await run(ids, { action: 'removeTags', tagIds: [tag.id] })
              if (created) await api.tags.remove(tag.id)
            }
          },
        }
      }),

    removeTag: (docs: readonly Document[], name: string) =>
      perform(docs, async () => {
        const done: { id: string; ids: string[] }[] = []
        let failed = 0
        const having = docs.flatMap((d) => d.tags.filter((x) => same(x.name, name)).map((tag) => ({ doc: d.id, tag: tag.id })))
        for (const [id, group] of groupBy(having, (x) => x.tag)) {
          const r = await run(group.map((x) => x.doc), { action: 'removeTags', tagIds: [id] })
          done.push({ id, ids: r.ok })
          failed += r.failed.length
        }
        return {
          ok: done.reduce((n, x) => n + x.ids.length, 0), failed,
          title: (count) => t('bulk.untagged', { count, name }),
          undo: async () => { for (const { id, ids } of done) await run(ids, { action: 'addTags', tagIds: [id] }) },
        }
      }),

    share: (docs: readonly Document[], target: { id: string; name: string }, permission: Share['permission']) =>
      perform(docs, async () => {
        const r = await run(docs.map((d) => d.id), { action: 'share', tenantId: target.id, permission })
        return {
          ok: r.ok.length, failed: r.failed.length,
          title: (count) => t('bulk.shared', { count, name: target.name }),
          undo: () => each(r.shareIds, (id) => api.shares.remove(id)),
        }
      }),

    move: (docs: readonly Document[], target: { id: string; name: string }, withMail: boolean) =>
      perform(docs, async () => {
        const moving = docs.filter((d) => d.tenantId !== target.id)
        const ids = new Set(moving.map((d) => d.id))
        const all = (await api.shares.list()).items
        const shares = all.filter((s) => s.subject === 'document' && ids.has(s.subjectId))
        const sharing = new Set(all.filter((s) => s.subject === 'tag').map((s) => s.subjectId))
        const r = await run([...ids], { action: 'move', tenantId: target.id, withMail })
        const moved = new Set(r.ok)
        return {
          ok: r.ok.length, failed: r.failed.length,
          title: (count) => t('bulk.moved', { count, name: target.name }),
          // Moving ends the shares of a document, leaves tags that share as suggestions and
          // takes over that an archive is without AI, so going back sets all of it up again.
          undo: async () => {
            const back = moving.filter((d) => moved.has(d.id))
            for (const [tenantId, group] of groupBy(back, (d) => d.tenantId)) await run(group.map((d) => d.id), { action: 'move', tenantId, withMail: true })
            for (const [tag, group] of groupBy(back.flatMap((d) => d.tags.filter((x) => sharing.has(x.id)).map((x) => ({ tag: x.id, doc: d.id }))), (x) => x.tag)) await run(group.map((x) => x.doc), { action: 'addTags', tagIds: [tag] })
            if (noAi(target.id)) await run(back.filter((d) => d.aiPolicy === 'standard').map((d) => d.id), { action: 'aiPolicy', aiPolicy: 'standard' })
            for (const group of groupBy(shares.filter((s) => moved.has(s.subjectId)), (s) => `${s.targetTenantId} ${s.permission}`).values()) {
              await run(group.map((s) => s.subjectId), { action: 'share', tenantId: group[0].targetTenantId, permission: group[0].permission })
            }
          },
        }
      }),

    withoutAi: (docs: readonly Document[]) =>
      perform(docs, async () => {
        const r = await run(docs.filter((d) => d.aiPolicy !== 'none').map((d) => d.id), { action: 'aiPolicy', aiPolicy: 'none' })
        return {
          ok: r.ok.length, failed: r.failed.length,
          title: (count) => t('bulk.withoutAi', { count }),
          undo: () => run(r.ok, { action: 'aiPolicy', aiPolicy: 'standard' }),
        }
      }),

    reprocess: (docs: readonly Document[]) =>
      perform(docs, async () => {
        const r = await run(docs.map((d) => d.id), { action: 'reprocess' })
        const just = r.failed.filter((f) => f.code === 'just_read').length
        if (just) toast({ title: t('bulk.justRead', { count: just }) })
        return { ok: r.ok.length, failed: r.failed.length - just, title: (count) => t('bulk.reprocessing', { count }) }
      }),

    destroy: (docs: readonly Document[]) =>
      perform(docs, async () => {
        const r = await run(docs.map((d) => d.id), { action: 'deletePermanently' })
        return { ok: r.ok.length, failed: r.failed.length, title: (count) => t('bulk.destroyed', { count }) }
      }),
  }
}
export type Bulk = ReturnType<typeof useBulk>

/** A few requests side by side; the first error stops the rest. */
async function each<T>(items: readonly T[], fn: (x: T) => Promise<unknown>) {
  const queue = [...items]
  await Promise.all(Array.from({ length: AT_ONCE }, async () => {
    for (let x = queue.shift(); x !== undefined; x = queue.shift()) await fn(x)
  }))
}
