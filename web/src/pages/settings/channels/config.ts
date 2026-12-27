import { ApiError, type Channel } from '@/api'

/**
 * Keys of `Channel.config` that the pages read and write, see docs/api.md. `password` is write-only: it is sent when it was typed
 * and never comes back. The `smtp…` keys and `hasPassword` are filled in by the server.
 */
export type ConfigKey = 'address' | 'allowedSenders' | 'password' | 'url' | 'host' | 'port' | 'username' | 'folder' | 'keyword' | 'moveTo' | 'sinceDays' | 'certSha256' | 'allowLocal' | 'path'
export type SetupKind = Extract<Channel['kind'], 'smtp' | 'jmap' | 'imap' | 'watch' | 'escl'>
export type FieldSpec = {
  key: ConfigKey
  type: 'text' | 'email' | 'url' | 'number' | 'password' | 'lines' | 'switch'
  required?: boolean
  /** Used when the field stays empty. */
  initial?: string
  /** Rarely needed, so shown on demand. */
  more?: boolean
}

const MAILBOX: FieldSpec[] = [
  { key: 'keyword', type: 'text', initial: 'aktenfuchs', more: true },
  { key: 'moveTo', type: 'text', more: true },
  { key: 'sinceDays', type: 'number', initial: '30', more: true },
]
const CERT: FieldSpec = { key: 'certSha256', type: 'text', more: true }
const LOCAL: FieldSpec = { key: 'allowLocal', type: 'switch' }
/** A mail server stands in our own network only now and then, a scanner nearly always. */
const MAIL_LOCAL: FieldSpec = { ...LOCAL, more: true }

export const FIELDS: Record<SetupKind, FieldSpec[]> = {
  smtp: [
    { key: 'address', type: 'email', required: true },
    { key: 'password', type: 'password' },
    { key: 'allowedSenders', type: 'lines' },
  ],
  imap: [
    { key: 'host', type: 'text', required: true },
    { key: 'port', type: 'number', required: true, initial: '993' },
    { key: 'username', type: 'text', required: true },
    { key: 'password', type: 'password', required: true },
    { key: 'folder', type: 'text', initial: 'INBOX' },
    ...MAILBOX,
    CERT,
    MAIL_LOCAL,
  ],
  jmap: [
    { key: 'url', type: 'url', required: true },
    { key: 'username', type: 'text', required: true },
    { key: 'password', type: 'password', required: true },
    { key: 'folder', type: 'text' },
    ...MAILBOX,
    CERT,
    MAIL_LOCAL,
  ],
  watch: [{ key: 'path', type: 'text', required: true }],
  escl: [{ key: 'url', type: 'url', required: true }, LOCAL, CERT],
}
/** Where a mailbox is. Shown on demand once it is known. */
export const PLACE: ConfigKey[] = ['host', 'port', 'url']
export const FETCHING: ConfigKey[] = ['folder', 'keyword', 'moveTo', 'sinceDays']
/** Belongs to a sign-in at a provider or mail server and cannot change. */
export const SIGNED_IN: ConfigKey[] = [...PLACE, 'username', 'password', 'certSha256', 'allowLocal']
export const isSetupKind = (kind: Channel['kind']): kind is SetupKind => kind in FIELDS

export type Draft = Partial<Record<ConfigKey, string>>
export type DraftError = 'required' | 'email' | 'url' | 'port' | 'days' | 'cert' | 'short' | 'again' | 'invalid'

export const MIN_PASSWORD = 12

const text = (v: unknown): string => (Array.isArray(v) ? v.map(String).join('\n') : typeof v === 'string' || typeof v === 'number' || v === true ? String(v) : '')
export const configText = (config: Channel['config'], key: string) => text(config[key])

export const emptyDraft = (kind: SetupKind): Draft => Object.fromEntries(FIELDS[kind].map((f) => [f.key, f.initial ?? '']))
/** Several folders are lines of the one field. */
export const toDraft = (kind: SetupKind, config: Channel['config']): Draft => Object.fromEntries(FIELDS[kind].map((f) => [f.key, f.type === 'password' ? '' : text(f.key === 'folder' ? (config.folders ?? config.folder) : config[f.key])]))

/** Going to another server, a stored password has to be typed again. */
const SERVER: ConfigKey[] = ['host', 'port', 'url', 'certSha256']

/** With a stored password an empty field means "keep the old one". */
export function checkDraft(kind: SetupKind, draft: Draft, old?: Channel['config']): Partial<Record<ConfigKey, DraftError>> {
  const hasPassword = old !== undefined && (old.hasPassword === true || Boolean(old.auth))
  const errors: Partial<Record<ConfigKey, DraftError>> = {}
  for (const f of FIELDS[kind]) {
    const v = (draft[f.key] ?? '').trim()
    if (!v) {
      if (f.required && !(hasPassword && f.type === 'password')) errors[f.key] = 'required'
    } else if (f.type === 'email' && !/^[^\s@]+@[^\s@]+$/.test(v)) errors[f.key] = 'email'
    else if (f.type === 'url' && !/^https?:\/\/[^\s/]+/i.test(v)) errors[f.key] = 'url'
    else if (f.key === 'port' && !(/^\d+$/.test(v) && Number(v) > 0 && Number(v) < 65536)) errors.port = 'port'
    else if (f.key === 'sinceDays' && !(/^\d+$/.test(v) && Number(v) <= 36500)) errors.sinceDays = 'days'
    else if (f.key === 'certSha256' && !/^([\da-f]{2}[:\s]?){32}$/i.test(v)) errors.certSha256 = 'cert'
  }
  if (kind === 'smtp' && draft.password && [...draft.password].length < MIN_PASSWORD) errors.password = 'short'
  if (old && hasPassword && !draft.password && (kind === 'imap' || kind === 'jmap') && SERVER.some((k) => (draft[k] ?? '').trim() !== configText(old, k))) errors.password = 'again'
  return errors
}

/** What the server found wrong, for the fields. */
export function serverErrors(err: unknown): Partial<Record<string, DraftError>> {
  if (!(err instanceof ApiError) || err.status !== 422) return {}
  return Object.fromEntries(Object.entries(err.fields).map(([key, reason]) => [key, reason === 'required' ? 'required' : reason === 'too_short' ? 'short' : 'invalid']))
}
export const CONFIG_KEYS = [...new Set(Object.values(FIELDS).flat().map((f) => f.key))]

/** Filled in by the server, so never sent. */
const READ_ONLY = ['password', 'hasPassword', 'smtpHost', 'smtpPort', 'smtpSecurity', 'auth', 'accountId', 'provider']

/** Keeps keys this version does not know, and leaves an untouched password out. */
export function toConfig(kind: SetupKind, draft: Draft, old: Channel['config'] = {}): Channel['config'] {
  const next: Channel['config'] = { ...old }
  for (const key of READ_ONLY) delete next[key]
  if (kind === 'smtp') delete next.username
  for (const f of FIELDS[kind]) {
    const raw = draft[f.key] ?? ''
    const v = f.type === 'password' ? raw : raw.trim()
    if (f.type === 'password') {
      if (v) next[f.key] = v
    } else if (f.type === 'switch') {
      if (v) next[f.key] = true
      else delete next[f.key]
    } else if (f.type === 'lines') next[f.key] = v.split(/[\n,;]+/).map((x) => x.trim()).filter(Boolean)
    else if (!v) delete next[f.key]
    else next[f.key] = f.type === 'number' ? Number(v) : f.type === 'email' ? v.toLowerCase() : v
  }
  delete next.folders
  if (typeof next.folder === 'string' && next.folder.includes('\n')) {
    next.folders = next.folder.split('\n')
    delete next.folder
  }
  // Nothing typed: known senders are enough, otherwise the server makes a password.
  if (kind === 'smtp' && !old.hasPassword && !next.password) {
    if ((next.allowedSenders as string[]).length) next.password = ''
    else next.generatePassword = true
  }
  return next
}

/** The detail that tells one channel from another in a list. */
export const channelTarget = (c: Pick<Channel, 'config'>) => configText(c.config, 'address') || configText(c.config, 'username') || configText(c.config, 'host') || configText(c.config, 'path') || configText(c.config, 'url')

/** Who a device may name as sender: its own address, or one from the list if that leaves it out. Null when only a pattern is known. */
export function senderFor(config: Channel['config']): string | null {
  const address = configText(config, 'address').toLowerCase()
  const allowed = configText(config, 'allowedSenders').toLowerCase().split('\n').filter(Boolean)
  const fits = allowed.some((a) => a === address || (a.startsWith('*@') && address.endsWith(a.slice(1))))
  return !allowed.length || fits ? address : (allowed.find((a) => !a.startsWith('*')) ?? null)
}

/** Mail domain of an address that already works, to complete a new one. */
export const knownDomain = (channels: readonly Channel[]) => channels.filter((c) => c.kind === 'smtp').flatMap((c) => configText(c.config, 'address').split('@')[1] ?? [])[0]

export type ServerAccess = { host: string; port: string; security: 'tls' | 'starttls' | 'none' | null } | null
/** Where a printer delivers. Null when the server does not say it: a guess would cost people an evening at the printer. */
export function serverAccess(config: Channel['config']): ServerAccess {
  const host = configText(config, 'smtpHost')
  const port = configText(config, 'smtpPort')
  if (!host || !port) return null
  const s = configText(config, 'smtpSecurity')
  return { host, port, security: s === 'tls' || s === 'starttls' || s === 'none' ? s : null }
}

export type Health = 'off' | 'error' | 'ok' | 'new'
export const health = (c: Pick<Channel, 'enabled' | 'lastError' | 'lastOkAt'>): Health => (!c.enabled ? 'off' : c.lastError ? 'error' : c.lastOkAt ? 'ok' : 'new')
