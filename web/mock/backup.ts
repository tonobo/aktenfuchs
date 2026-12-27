import type * as T from '../src/api/types'
import { checkCharacter, GROUPS, keyMistake } from '../src/pages/settings/backup/key.ts'
import { Fail } from './handler.ts'

/** What the server knows about its backups, and what the mock has to remember to play the store. */
export type BackupDb = {
  status: Omit<T.BackupStatus, 'notice' | 'ready'>
  /** Somebody has said on the server that there shall be no backup. */
  ended: boolean
  /** The text of each key by its id. The real server does not know it. */
  texts: Map<string, string>
  snapshots: Map<string, T.BackupSnapshot[]>
}

const ALPHABET = '0123456789ABCDEFGHJKMNPQRSTVWXYZ'
/** Only somebody with a recovery key can read this in a snapshot. */
export const PROOF = 'ABCD-1234'
const hex = (n: number) => Array.from({ length: n }, () => '0123456789abcdef'[Math.floor(Math.random() * 16)]).join('')
const now = () => new Date().toISOString()
const clean = (key: string) => key.replace(/[\s-]/g, '').toUpperCase()

export function newKeyText(): string {
  const group = (g: number) => {
    // The last group carries only the end of the key, so its last digit is a multiple of 16.
    const four = Array.from({ length: 4 }, (_, i) => ALPHABET.charAt(Math.floor(Math.random() * (g === GROUPS - 1 && i === 3 ? 2 : 32)) * (g === GROUPS - 1 && i === 3 ? 16 : 1))).join('')
    return four + checkCharacter(g, four)
  }
  return ['AFR1', ...Array.from({ length: GROUPS }, (_, g) => group(g))].join('-')
}

const invalid = (field: string, reason = 'invalid') => new Fail(422, 'unprocessable', { [field]: reason })
/** An answer with a secret, for no cache. */
const secret = (body: unknown, status = 200) => Response.json(body, { status, headers: { 'Cache-Control': 'no-store' } })

/** Names of buckets and keys play the cases: a bucket with `missing`, `open` or `rules` in its name, a secret `wrong`, an access key id with `read`. */
function tryAccess(place: { bucket: string }, id: string, key: string) {
  if (place.bucket.includes('missing')) throw invalid('place', 'no_bucket')
  if (key === 'wrong') throw invalid('accessKeyId', 'wrong_access')
  if (id.toLowerCase().includes('read')) throw invalid('accessKeyId', 'denied')
}

function probe(bucket: string): T.BackupTest {
  const open = bucket.includes('open')
  const good = (['store', 'lock', 'delete', 'shorten', 'weaken', 'extend', 'overwrite', 'hide', 'parts'] as const).map((what) => ({ what, ok: true }))
  return {
    at: now(), works: true, locks: !open, holds: !open, extends: !open, deletes: !open, unclear: false,
    findings: open ? [{ what: 'lock', ok: false, detail: 'an object with a lock is refused: the store answers 400 InvalidRequest' }, { what: 'store', ok: true }] : good,
  }
}

export function backupTarget(id: string, name: string, place: Partial<T.BackupPlace>, cleanupDays: number, createdAt = now()): T.BackupTarget {
  const test = probe(name)
  return {
    id, name, enabled: true, allowUnlocked: false, lockDays: 90, yearLockDays: null, keepDaily: 7, keepWeekly: 5, keepMonthly: 12, hour: 2, createdAt,
    place: { endpoint: 'https://s3.example.org', region: 'eu-1', bucket: name, virtualHost: false, private: false, ...place, prefix: `aktenfuchs-${hex(12)}/` },
    test, protected: test.holds, settled: false, shortestLock: null, running: false, progress: null, requested: false, lastOkAt: null, lastError: null, lastErrorAt: null, nextTryAt: null,
    checkedAt: null, provedAt: null, problems: [], settings: { versioning: true, objectLock: test.holds, cleanupDays, deletesVisible: false }, snapshots: 0, bytes: 0,
  }
}

export function snapshot(createdAt: string, yearly = false): T.BackupSnapshot {
  return {
    id: createdAt.replace(/\D/g, '').slice(0, 14), createdAt, yearly, bytes: 3_920_000_000, addedBytes: 14_200_000, documents: 1284, files: 5120, damaged: 0, unusual: null, bad: false,
    lockedUntil: new Date(Date.parse(createdAt) + 90 * 86_400_000).toISOString(), checkedAt: createdAt, provedAt: null,
  }
}

export const emptyBackup = (): BackupDb => ({ status: { keys: [], expected: false, targets: [], restored: null }, ended: false, texts: new Map(), snapshots: new Map() })

const isReady = (keys: T.RecoveryKey[]) => keys.filter((k) => k.confirmedAt).length >= 2

function status({ status: s, ended }: BackupDb): T.BackupStatus {
  const ready = isReady(s.keys)
  const used = s.targets.filter((t) => t.enabled)
  const old = (t: T.BackupTarget) => Date.now() - Date.parse(t.lastOkAt ?? t.createdAt) > 36 * 3_600_000
  const notice = s.restored && !s.restored.resumedAt ? 'restored'
    : used.some(old) ? 'late'
    : !used.length && !ended ? 'none'
    : used.some((t) => !ready || (!t.protected && !t.allowUnlocked) || t.problems.length > 0) ? 'problem' : ''
  return { ...s, ready, notice }
}

type Ctx = { p: Record<string, string>; body: <B>() => Promise<B> }
type Options = { db: () => BackupDb; newId: () => string; later: (ms: number, fn: () => void) => void; stepMs: number }

/** The routes below /admin/backup, except those about a restore. */
export function backupRoutes({ db, newId, later, stepMs }: Options): [string, (c: Ctx) => unknown][] {
  const target = (id: string | undefined) => {
    const t = db().status.targets.find((x) => x.id === id)
    if (!t) throw new Fail(404, 'not_found')
    return t
  }
  const key = (id: string | undefined) => {
    const k = db().status.keys.find((x) => x.id === id)
    if (!k) throw new Fail(404, 'not_found')
    return k
  }
  function run(t: T.BackupTarget) {
    if (!isReady(db().status.keys) || !(t.protected || t.allowUnlocked)) {
      Object.assign(t, { requested: false, lastError: 'Backups need at least two recovery keys that were typed in again.', lastErrorAt: now() })
      return
    }
    Object.assign(t, { requested: false, running: true, progress: { phase: 'files', done: 1_600_000_000, total: 3_920_000_000, at: now() } })
    later(stepMs * 3, () => {
      const s = snapshot(now())
      db().snapshots.set(t.id, [s, ...(db().snapshots.get(t.id) ?? [])])
      Object.assign(t, { running: false, progress: null, lastOkAt: s.createdAt, checkedAt: s.createdAt, lastError: null, lastErrorAt: null, shortestLock: s.lockedUntil, snapshots: t.snapshots + 1, bytes: s.bytes })
    })
  }
  return [
    ['GET /admin/backup', () => status(db())],
    ['POST /admin/backup/keys', async ({ body }) => {
      const b = await body<{ names?: string[]; existingKey?: string }>()
      const { status: s, texts } = db()
      const names = (b.names ?? []).map((n) => n.trim())
      if (!names.length || names.length > 10 || names.some((n) => !n || n.length > 100)) throw invalid('names')
      if (s.keys.length) {
        if (!b.existingKey || keyMistake(b.existingKey)) throw invalid('existingKey')
        if (![...texts].some(([id, text]) => s.keys.some((k) => k.id === id) && clean(text) === clean(b.existingKey ?? ''))) throw invalid('existingKey')
      }
      if (s.keys.length + names.length < 2) throw invalid('names')
      const all = [...s.keys.map((k) => k.name), ...names].map((n) => n.toLowerCase())
      if (new Set(all).size < all.length) throw new Fail(409, 'conflict')
      const made = names.map((name): T.NewRecoveryKey => ({ id: hex(16), name, createdAt: now(), confirmedAt: null, text: newKeyText() }))
      for (const { text, ...k } of made) {
        s.keys.push(k)
        texts.set(k.id, text ?? '')
      }
      return secret({ keys: made }, 201)
    }],
    ['DELETE /admin/backup/keys', () => {
      const { status: s, snapshots } = db()
      if (isReady(s.keys) || [...snapshots.values()].some((x) => x.length)) throw new Fail(409, 'conflict')
      s.keys = []
    }],
    ['POST /admin/backup/keys/:id/confirm', async ({ p, body }) => {
      const typed = (await body<{ key?: string }>()).key ?? ''
      if (keyMistake(typed)) throw invalid('key')
      const wanted = db().texts.get(p.id ?? '')
      if (wanted !== undefined && clean(wanted) !== clean(typed)) throw invalid('key')
      key(p.id).confirmedAt ??= now()
    }],
    ['DELETE /admin/backup/keys/:id', ({ p }) => {
      const s = db().status
      const rest = s.keys.filter((k) => k !== key(p.id))
      if (!isReady(rest)) throw new Fail(409, 'conflict')
      s.keys = rest
    }],
    ['POST /admin/backup/targets', async ({ body }) => {
      const b = await body<T.BackupTargetInput & { place: T.BackupPlace }>()
      if (b.place.private) throw invalid('place')
      if (!b.name?.trim()) throw invalid('name', 'required')
      if (b.cleanupDays && b.cleanupDays < 30) throw invalid('cleanupDays')
      if (!b.accessKeyId || !b.secretAccessKey) throw invalid('accessKeyId')
      if (!b.place.endpoint?.startsWith('https://')) throw invalid('place', 'https_required')
      if (/^https:\/\/(localhost|127\.|10\.|192\.168\.)/.test(b.place.endpoint)) throw invalid('place', 'private_address')
      if (!b.place.bucket) throw invalid('place')
      tryAccess(b.place, b.accessKeyId, b.secretAccessKey)
      if (b.cleanupDays && b.place.bucket.includes('rules')) throw invalid('cleanupDays', 'foreign_rules')
      const t = { ...backupTarget(newId(), b.place.bucket, b.place, b.cleanupDays ?? 0), name: b.name.trim() }
      const d = db()
      d.status.targets.push(t)
      d.status.expected = true
      d.ended = false
      return Response.json(t, { status: 201 })
    }],
    ['PATCH /admin/backup/targets/:id', async ({ p, body }) => {
      const t = target(p.id)
      const { accessKeyId, secretAccessKey, cleanupDays, ...b } = await body<Partial<T.BackupTarget> & { accessKeyId?: string; secretAccessKey?: string; cleanupDays?: number }>()
      if (Boolean(accessKeyId) !== Boolean(secretAccessKey)) throw invalid('secretAccessKey')
      if (cleanupDays && cleanupDays < 30) throw invalid('cleanupDays')
      if (accessKeyId && secretAccessKey) {
        if (secretAccessKey === 'wrong') throw invalid('accessKeyId', 'wrong_access')
        if (accessKeyId.toLowerCase().includes('read')) throw invalid('accessKeyId', 'denied')
      }
      if (cleanupDays) {
        if (t.place.bucket.includes('rules')) throw invalid('cleanupDays', 'foreign_rules')
        if (t.settings) t.settings.cleanupDays = cleanupDays
      }
      Object.assign(t, b)
    }],
    ['DELETE /admin/backup/targets/:id', ({ p }) => {
      const d = db()
      const t = target(p.id)
      d.status.targets = d.status.targets.filter((x) => x !== t)
      d.snapshots.delete(t.id)
    }],
    ['POST /admin/backup/targets/:id/test', ({ p }) => {
      const t = target(p.id)
      t.test = probe(t.place.bucket)
      t.protected = t.test.holds
      return t.test
    }],
    ['POST /admin/backup/targets/:id/run', ({ p }) => {
      const t = target(p.id)
      t.requested = true
      later(stepMs * 2, () => run(t))
      return new Response(null, { status: 202 })
    }],
    ['POST /admin/backup/targets/:id/sheet', async ({ p, body }) => {
      const t = target(p.id)
      const b = await body<{ accessKeyId?: string; secretAccessKey?: string }>()
      if (!b.accessKeyId || !b.secretAccessKey) throw invalid('accessKeyId', 'required')
      if (b.secretAccessKey === 'wrong') throw invalid('accessKeyId', 'wrong_access')
      if (!b.accessKeyId.toLowerCase().includes('read')) throw invalid('accessKeyId', 'can_write')
      const q = new URLSearchParams({ b: t.place.bucket, e: t.place.endpoint, k: b.accessKeyId, p: t.place.prefix, r: t.place.region, s: b.secretAccessKey })
      return secret({ place: `aktenfuchs-backup:?${q.toString()}` })
    }],
    ['GET /admin/backup/targets/:id/snapshots', ({ p }) => ({ items: db().snapshots.get(target(p.id).id) ?? [] })],
    ['POST /admin/backup/proof', async ({ body }) => {
      if ((await body<{ code?: string }>()).code?.trim().toUpperCase() !== PROOF) throw invalid('code')
      for (const t of db().status.targets) t.provedAt = now()
    }],
  ]
}
