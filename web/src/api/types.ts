// Hand-written from docs/api.md. Keep the first part identical to the contract.

export type Role = 'viewer' | 'editor' | 'admin'
export type AiPolicy = 'standard' | 'none'
export type TenantKind = 'person' | 'business' | 'virtual'
export type DocStatus = 'processing' | 'inbox' | 'filed' | 'trashed' | 'part'
export type Tenant = {
  id: string
  kind: TenantKind
  name: string
  color: string
  role: Role | null
  hasLogin: boolean
  aiPolicyDefault: AiPolicy
  members?: Member[]
}
export type Member = {
  userId: string
  name: string
  email: string
  role: Role
  pending: boolean
}
export type User = {
  id: string
  name: string
  email: string
  locale: 'de' | 'en'
  theme: 'system' | 'light' | 'dark'
  mascot: 'full' | 'quiet' | 'off'
  isAdmin: boolean
  personalTenantId: string
}
export type Me = {
  user: User
  tenants: Tenant[]
  inboxCount: number
  /** People an admin has to let in; always 0 for everybody else. */
  waitingAccounts: number
  /** Set for whom a group of the sign-on service gives something: until when to sign in again. */
  signIn: { by: string; /** or it has passed */ soon: boolean; /** false: only AI depends on it */ access: boolean } | null
  invitations: Tenant[]
  /** After a restore from a backup, until the person has seen it: the moment that the server went back to. */
  restoredTo: string | null
  /** What of the person is off since a restore. */
  restoredOff: ('calendar' | 'tokens' | 'webhooks' | 'firefly')[]
  features: { ai: boolean; ocr: boolean; push: boolean; vapidPublicKey?: string; scan: boolean; mail: boolean; connect: boolean }
}
export type Tag = {
  id: string
  tenantId: string
  name: string
  color: string
  parentId: string | null
  documentCount?: number
}
export type Correspondent = {
  id: string
  tenantId: string
  name: string
  aliases: string[]
  emailDomains: string[]
  ibans: string[]
  documentCount?: number
}
// key set for built-ins, UI translates
export type Category = {
  id: string
  tenantId: string
  key: string | null
  name: string
  color: string
}
export type Fact = {
  id: string
  key: string
  type: 'money' | 'date' | 'text' | 'number' | 'iban'
  value: string
  currency?: string
  source: 'einvoice' | 'ai' | 'user' | 'import' | 'local'
  confidence: number
}
// built-in fact keys: gross net tax invoice_number due_date iban contract_end notice_period_days cancel_by warranty_until customer_number
// recipient (only of a document for somebody who is not here)
export type Access = {
  owner: boolean
  canEdit: boolean
  sharedVia: { shareId: string; targetTenantId: string; targetName: string }[]
}
export type Document = {
  id: string
  tenantId: string
  tenantName: string
  title: string
  docDate: string | null
  addedAt: string
  status: DocStatus
  aiPolicy: AiPolicy
  lang: 'de' | 'en' | null
  pageCount: number
  mime: string
  size: number
  correspondent: { id: string | null; name: string } | null
  category: { id: string | null; name: string; key: string | null } | null
  tags: Tag[]
  suggestedTags: Tag[]
  facts: Fact[]
  source: { kind: 'upload' | 'share_target' | 'camera' | 'mail' | 'smtp' | 'watch' | 'escl' | 'import'; channelId?: string; channelName?: string; from?: string; subject?: string; messageId?: string; date?: string }
  access: Access
  processing?: { step: string; error?: string }
  hasEInvoice: boolean
  missingAttachment: boolean
  duplicateOf?: string
}
export type Handover = {
  id: string
  documentId: string
  title: string
  fromTenantId: string
  fromName: string
  toTenantId: string
  toName: string
  createdAt: string
}
export type Suggestion = {
  kind: 'share' | 'owner' | 'auto_file_skipped'
  tenantId?: string
  tenantName?: string
  reason: string
}
export type DocumentDetail = Document & {
  suggestions: Suggestion[]
  files: { role: 'original' | 'archive' | 'rendered' | 'thumbnail'; mime: string; size: number; filename: string; version: number; protection?: Protection; own?: boolean }[]
  links: Link[]
  /** The documents it was joined from, in order. */
  madeOf: Part[]
  /** The stack that it is a part of, if the reader sees that. */
  partOf: Part | null
  /** The same paper once more. These stand behind this document. */
  duplicates: Part[]
  shares: Share[]
  history: { at: string; actor: string; action: string; detail: Record<string, unknown> }[]
}
export type Part = { id: string; title: string; pageCount: number }
export type Link = {
  id: string
  kind: 'document' | 'url' | 'firefly' | 'mail'
  targetId?: string
  title: string
  url?: string
}
export type Share = {
  id: string
  subject: 'document' | 'tag' | 'channel'
  subjectId: string
  subjectName: string
  ownerTenantId: string
  targetTenantId: string
  targetName: string
  targetKind: TenantKind
  permission: 'read' | 'edit'
  createdAt: string
}
// secrets are write-only
export type Channel = {
  id: string
  tenantId: string
  kind: 'smtp' | 'jmap' | 'imap' | 'watch' | 'escl' | 'upload' | 'import'
  name: string
  enabled: boolean
  aiPolicy: AiPolicy
  defaultTagIds: string[]
  autoFile: 'off' | 'confident' | 'always'
  config: Record<string, unknown>
  lastOkAt: string | null
  lastError: string | null
  problem: ChannelProblem | null
  /** False for a mailbox that somebody else has signed in to. Its folder and login are theirs. */
  mine?: boolean
}
export type ChannelProblem = 'login_expired' | 'login_refused' | 'mailbox_refused' | 'operator' | 'folder'
/** `server`: at the mail server itself. */
export type MailAuth = 'google' | 'microsoft' | 'server'
export type MailProvider = 'gmail' | 'outlook' | 'icloud' | 'gmx' | 'webde' | 'tonline' | 'yahoo' | 'mailboxorg' | 'posteo' | 'fastmail' | 'other'
/** An empty provider: nothing is known. `own`: the address has a domain of its own. */
export type FoundMailbox = { provider: MailProvider | ''; host?: string; port?: number; own: boolean }
/** A mailbox somebody has signed in to and that is no channel yet. */
export type MailboxLogin = { id: string; kind: 'imap' | 'jmap'; provider: MailProvider; username: string; auth?: MailAuth }
/** A mailbox that a sign-in at a mail server opens. `main`: of the person who signed in. */
export type MailAccount = { id: string; name: string; main: boolean }
/** Which mail server, by name, and how to connect to it. */
export type MailServer = { host?: string; certSha256?: string; allowLocal?: boolean }
export type MailFolder = { name: string; mails: number | null; role?: 'inbox' | 'all' | 'archive' | 'sent' | 'drafts' | 'junk' | 'trash' }
/** Kinds of mails that a mailbox can be limited to. */
export type MailPreview = { mails: number; withAttachments: number; more: boolean }
export type MailRule = 'always' | 'never'
export type MailVerdict = 'bill' | 'contract' | 'document' | 'nothing' | 'unsure'
export type MailView = 'take' | 'unsure' | 'leave' | 'taken'
/** Counts of a mailbox to choose from. Only mails that are not ordered count as take, unsure and leave. */
export type MailChoices = {
  mine: boolean
  total: number
  take: number
  unsure: number
  leave: number
  waiting: number
  taken: number
  failed: number
  senders: number
  listedTo: string | null
  listed: boolean
  since: string | null
  open: number
  judging: boolean
  /** The AI also looks among what is left out, first at the senders. */
  sifting: boolean
  unsifted: number
  noAi: boolean
  waits: string | null
  /** Mails set aside before the server has looked into their text. */
  unsearched: number
  batches: { id: string; mails: number; last: string }[]
}
export type ListedMail = { key: string; sender: string; senderName: string; subject: string; sentAt: string; files: string[]; choice: 'take' | 'unsure' | 'leave'; reason: 'you' | 'sender' | 'sign' | 'model' | 'open' | 'held'; verdict: MailVerdict | null; ordered: boolean; takenAt: string | null; problem: string | null }
/** A mail as it is in the mailbox now. show is empty for a file that can only be downloaded. */
export type MailLook = { from: string; to: string; text: string; files: { name: string; size: number; show: 'pdf' | 'image' | '' }[] }
// sender is a company, or the address of a person at a mail provider. senderName is empty if they are several.
export type ListedSender = { sender: string; senderName: string; address: string; addresses: number; rule: MailRule | null; take: number; unsure: number; leave: number; taken: number; latest: string; subjects: string[] }
// html is escaped, only <mark>
export type SearchHit = {
  document: Document
  snippets: { page: number; html: string }[]
  score: number
  matched: ('text' | 'exact' | 'vector')[]
}
export type Chat = {
  id: string
  title: string
  tenantScope: string | null
  documentId: string | null
  mode: ChatMode
  updatedAt: string
}
/** What Fips may do in a chat: only read; propose every change; make small changes at once; propose only what others get to see or nothing brings back. */
export type ChatMode = 'read' | 'ask' | 'edit' | 'auto'
/** A change that Fips proposes or has made. */
export type ChatAction = {
  id: string
  /** The tool, for example `change_documents`. Old ones are `tag_document` and `create_reminder`. */
  kind: string
  /** What exactly, for example `trash`. May be empty. */
  op: string
  /** Whole sentences in the language of the person. Empty when a document of it is gone. */
  summary: string
  /** `running` and `undoing`, when nothing follows: nobody knows how it ended. */
  state: 'open' | 'running' | 'done' | 'failed' | 'rejected' | 'undoing' | 'undone'
  /** The first ones that the person can open, all of them with `ask`. */
  documents: { id: string; title: string }[]
  /** Of all documents. */
  count: number
  /** Single documents that stayed as they were. */
  failed: { id: string; code: string }[]
  /** `changed`: what would happen is no longer what stood on the card. */
  error?: string
  canUndo: boolean
  /** Waits for the person in every mode, because others get to see something or nothing brings it back. */
  ask: boolean
}
export type Citation = {
  n: number
  documentId: string
  title: string
  page: number | null
  available: boolean
}
export type ChatMessage = {
  id: string
  role: 'user' | 'assistant'
  content: string
  citations: Citation[]
  toolCalls: { name: string; summary: string }[]
  actions: ChatAction[]
  excludedNoAi: number
  error?: string
  /** The answer was stopped, so `content` is only its beginning. */
  stopped?: boolean
  createdAt: string
}
export type Deadline = {
  id: string
  documentId: string
  documentTitle: string
  tenantId: string
  kind: 'due' | 'cancel_by' | 'warranty' | 'reminder'
  date: string
  amount?: string
  currency?: string
  done: boolean
  note?: string
}
/** Estimated cost of this month in euros. */
export type AiSpent = { chat: number; documents: number; search: number; total: number }
/** Why no request to an AI goes out now. */
export type AiRefusal = 'not_allowed' | 'cap' | 'cap_total'
/** Why nothing goes to an own AI. `own_stopped`: the account is gone. */
export type OwnAiRefusal = 'own_cap' | 'own_off' | 'own_stopped'
export type AiProblem = 'key' | 'budget' | 'model' | 'unreachable' | 'answer' | 'rate_limited' | 'missing'
export type OwnAiKind = 'hetzner' | 'other'
export type MyAi = {
  enabled: boolean
  allowed: boolean
  cap: number | null
  spent: AiSpent
  refusal: AiRefusal | null
  /** Documents that go on by themselves. */
  waiting: number
  /** Names of the archives whose documents count here. */
  paysFor: string[]
  /** Who can change it. */
  admins: string[]
  /** False: the price of a model is a guess. */
  priced: boolean
  /** Set if some prices were in dollars. */
  eurPerUsd: number | null
  month: string
  resumes: string
  /** People may bring their own AI. */
  ownAllowed: boolean
  /** With an account of one's own, the amounts and limits above do not matter. */
  own: OwnAi | null
  /** Archives that the user manages, and where their documents go. */
  tenants: AiTenant[]
}
export type OwnAi = {
  kind: OwnAiKind
  baseUrl: string
  hasScanKey: boolean
  modelChat: string
  modelExtract: string
  /** Search by meaning works. */
  meaning: boolean
  cap: number | null
  spent: AiSpent
  priced: boolean
  eurPerUsd: number | null
  problem: AiProblem | null
  problemAt: string | null
  refusal: OwnAiRefusal | null
  waiting: number
}
export type AiTenant = {
  id: string
  name: string
  /** The user's own archive. */
  person: boolean
  goes: 'installation' | 'mine' | 'other' | 'stopped'
  /** Whose account it is. */
  owner: string
  /** The AI of others may read what is shared. */
  others: boolean
  /** The provider of the account, both empty if it is not an own one. */
  kind: OwnAiKind | ''
  baseUrl: string
  /** Who has decided last where the documents go. */
  setBy: string
  setByMe: boolean
  setAt: string | null
}
/** Without a key the stored one is used, if the address is the same. */
export type OwnAiInput = { kind: OwnAiKind; baseUrl?: string; key?: string; scanKey?: string; modelChat?: string; modelExtract?: string }
export type AiTest = { usable: boolean; items: { what: 'chat' | 'tools' | 'structured' | 'meaning' | 'scans'; ok: boolean; problem?: AiProblem }[] }
export type AiPerson = {
  /** Null: what belongs to nobody. */
  userId: string | null
  name: string
  disabled: boolean
  allowed: boolean
  /** Allowed, but it rests until the person signs in again. */
  lapsed: boolean
  /** A group of the identity provider decides about `allowed`. */
  managed: boolean
  capMode: 'default' | 'none' | 'own'
  ownCap: number | null
  /** The one that counts. */
  cap: number | null
  spent: AiSpent
  waiting: number
}
export type AiCosts = {
  enabled: boolean
  newUsersAllowed: boolean
  /** People may bring their own AI. */
  ownAllowed: boolean
  userCap: number | null
  totalCap: number | null
  /** False: nobody has decided yet, it is the one that every installation starts with. */
  totalCapChosen: boolean
  spent: AiSpent
  eurPerUsd: number | null
  month: string
  resumes: string
  items: AiPerson[]
  unpriced: { provider: string; model: string; cost: number }[]
}
export type Tip = {
  key: string
  /** Closing it is enough: it comes back next month at the earliest. */
  once?: boolean
  params: Record<string, string|number>
  href?: string
}
export type Job = {
  id: string
  kind: string
  documentId: string | null
  state: 'queued' | 'running' | 'done' | 'dead'
  attempts: number
  error?: string
  updatedAt: string
}

export type DocumentStep = NonNullable<Document['processing']>['step']
/** What an original asks for before it opens or prints. The version of aktenfuchs has none of it. */
export type Protection = 'password' | 'restricted'
/** `file` is the one to hand out: without a password if there is such a version, otherwise the original. */
export type ContentKind = 'file' | 'original' | 'archive' | 'rendered' | 'thumbnail'

export type ErrorCode =
  | 'bad_request'
  | 'unauthorized'
  /** Signed in, but an admin still has to let this person in. */
  | 'approval_pending'
  | 'sign_in_again'
  | 'forbidden'
  | 'not_found'
  | 'conflict' | 'part_of_stack' | 'part_without_ai'
  /** People would see more documents by it; `fields` has their names in `with` and the number in `documents`. */
  | 'would_share'
  | 'too_large'
  | 'unprocessable'
  | 'rate_limited'
  | 'internal'
  /** The AI provider has a problem. */
  | 'ai_unavailable'
  /** Whoever pays may not use AI now, see `MyAi`. */
  | 'ai_not_allowed'
  /** The own AI of the archive cannot be used now. */
  | 'ai_own'
  | 'ai_cap'
  | 'ai_cap_total'
  /** Requests on their way may need the rest below the limit. */
  | 'ai_busy'
  | 'ai_own_cap'
  | 'ai_own_off'
  | 'ai_own_stopped'
  /** The provider of an own AI does not work. */
  | 'ai_own_failed'
  /** The owner of a document keeps to another AI. */
  | 'ai_closed'
  | 'ai_not_usable'
  /** The function is not set up on this server. */
  | 'unavailable'
  | 'try_later'
  /** Why an app cannot ask for access. */
  | 'unknown_app'
  | 'app_unreachable'
  | 'bad_redirect'
  | 'bad_app_request'
export type StackPart = { id: string; title: string; pageCount: number; mime: string }
/** Documents that seem to belong together, in order. `missing` are page numbers that nobody has. */
export type StackProposal = { id: string; tenantId: string; documents: StackPart[]; missing: number[]; /** Of the small model. */ verdict: 'yes' | 'no' | 'unsure' | ''; /** They differ in who sees them or in their AI policy. */ mixed: boolean }
/** What aktenfuchs has joined by itself. */
export type JoinedStack = { id: string; tenantId: string; document: StackPart; parts: number; at: string }
export type Stacks = { open: StackProposal[]; joined: JoinedStack[] }
/** `only` are words that the other one does not have, `digital` means that it has a text of its own. */
export type DuplicatePaper = StackPart & {
  status: DocStatus; date: string | null; correspondent: string; amount: string; currency: string; number: string
  source: Document['source']['kind']; addedAt: string; hasEInvoice: boolean; digital: boolean; only: string[]
}
/** Two documents that seem to be the same paper, first the one that is better to read. */
export type DuplicateProposal = { id: string; tenantId: string; documents: [DuplicatePaper, DuplicatePaper]; /** Others see them differently. */ mixed: boolean }
export type List<T> = { items: T[]; nextCursor: string | null; total: number }
export type AuthConfig = { oidc: boolean; local: boolean; demo: boolean }
export type Directory = {
  users: { id: string; name: string }[]
  /** `managed`: others look after the archive of this person and see what is shared with it. */
  tenants: { id: string; name: string; kind: TenantKind; managed?: boolean }[]
}
export type DocumentFilter = {
  status?: DocStatus
  tenant?: string
  tag?: string[]
  correspondent?: string
  category?: string
  from?: string
  to?: string
  amountMin?: string
  amountMax?: string
  mime?: string
  shared?: 'with_me' | 'by_me'
  ai?: 'none'
  source?: Document['source']['kind']
  /** Only documents of the own tenants, nothing that others share. */
  own?: 1
  sort?: 'added' | 'date' | 'title' | 'amount'
  dir?: 'asc' | 'desc'
}
export type DocumentPatch = {
  title?: string
  docDate?: string | null
  correspondentName?: string | null
  categoryId?: string | null
  /** The confirmed tags. Other suggestions stay as they are. */
  tagIds?: string[]
  /** The suggestions that remain; leaving one out rejects it. */
  suggestedTagIds?: string[]
  /** Single tags, which leaves alone what another device does to the others. Removing also rejects a suggestion. */
  addTagIds?: string[]
  removeTagIds?: string[]
  /** What the page showed. If somebody else has entered another value since, the answer is 409 with the field. */
  was?: Pick<DocumentPatch, 'title' | 'docDate' | 'correspondentName' | 'categoryId'>
  aiPolicy?: AiPolicy
  lang?: 'de' | 'en' | null
}
export type FactInput = Pick<Fact, 'key' | 'type' | 'value' | 'currency'>
export type PageOp = { page: number; rotate?: 90 | 180 | 270; delete?: true }
export type BulkAction = 'file' | 'trash' | 'restore' | 'addTags' | 'removeTags' | 'move' | 'share' | 'reprocess' | 'aiPolicy' | 'deletePermanently'
export type BulkRequest = {
  ids: string[]
  action: BulkAction
  tagIds?: string[]
  tenantId?: string
  permission?: Share['permission']
  /** For `move`: the mail that a document came with goes along. */
  withMail?: boolean
  /** For `aiPolicy`. */
  aiPolicy?: AiPolicy
}
/** `shareIds` only for `share`, so that undo can revoke them. */
export type BulkResult = { ok: string[]; failed: { id: string; code: string }[]; shareIds?: string[] }
export type UploadResult = { items: { filename: string; documentId?: string; duplicateOf?: string; error?: string }[] }
export type PageText = { n: number; text: string; source: string }
export type LinkInput = { kind: Link['kind']; targetId?: string; url?: string; title?: string }
export type ShareInput = Pick<Share, 'subject' | 'subjectId' | 'targetTenantId' | 'permission'>
export type SearchResult = {
  items: SearchHit[]
  /** `periodText` is the wording that was taken for a period, such as "letztes Jahr". */
  interpreted: { from?: string; to?: string; periodText?: string; phrases: string[] }
  total: number
  degraded: boolean
  degradedReason: 'not_configured' | 'provider' | 'ai_not_allowed' | 'ai_cap' | 'ai_own' | 'no_meaning' | null
  nextCursor: string | null
}
/** `noPeriod` switches the recognition of periods in the text off. */
export type SearchQuery = { q: string; noPeriod?: 1 } & DocumentFilter
export type QuickResult = { documents: Document[]; tags: Tag[]; correspondents: Correspondent[] }
export type DeadlineQuery = { from?: string; to?: string; done?: boolean; tenant?: string }
export type ChatDetail = Chat & { messages: ChatMessage[] }
export type Stats = {
  documentsPerMonth: { month: string; count: number }[]
  /** `id` is null if a row stands for several entries or for none. */
  spendByCategory: { id: string | null; categoryName: string; key: string | null; total: string; currency: string }[]
  spendByCorrespondent: { id: string | null; name: string; total: string; currency: string }[]
  spendPerMonth: { month: string; total: string; currency: string }[]
  bySource: { kind: Document['source']['kind']; count: number }[]
  processing: { queued: number; dead: number }
  ai: { month: string; provider: string; model: string; tokens: number; pages: number; cost: string }[]
}
/** What `/stats` and its companions can be limited to. */
export type StatsQuery = { from?: string; to?: string; tenant?: string; own?: boolean }
/** `before` is the same span a year earlier; the later one ends today at the latest. */
export type SpendChange = { id: string | null; name: string; key?: string | null; total: string; before: string; currency: string }
export type RecurringCost = {
  correspondentId: string | null
  name: string
  categoryName?: string
  categoryKey: string | null
  every: 'month' | 'quarter' | 'half_year' | 'year'
  amount: string
  currency: string
  /** An estimate: the last amount, or the average if it `varies`. */
  perYear: string
  varies: boolean
  first: string
  last: string
  count: number
  before?: string
  since: string | null
}
export type SpendingStats = {
  compared: { from: string; to: string; beforeFrom: string; beforeTo: string } | null
  totals: { currency: string; total: string; before: string; count: number; beforeCount: number }[]
  /** `name` is `YYYY-MM` of the later year. */
  months: SpendChange[]
  categories: SpendChange[]
  correspondents: SpendChange[]
  recurring: RecurringCost[]
}
export type SharedCount = { tenantId: string; name: string; count: number }
export type FilingStats = {
  /** Only what the person has filed in the period. */
  filed: number
  waitSeconds: number
  recognized: number
  corrected: number
  deadlinesMet: number
  deadlinesLate: number
  deadlinesOpen: number
  /** From here on the state of now. */
  inbox: number
  oldestInbox: string | null
  sharedWithMe: SharedCount[]
  sharedByMe: number
  sharedTo: SharedCount[]
  storage: { tenantId: string; bytes: number }[]
}
/** Only about the person who asks. `cost` is an estimate in EUR. */
export type FipsStats = { questions: number; chats: number; documents: number; cost: string }
/** The documents behind a number. */
export type StatsList = 'filed' | 'corrected' | 'late' | 'open' | 'read' | 'largest'
export type StatsDocument = { id: string; title: string; tenantId: string; date: string; size: number }

// ---------------------------------------------------------------------------
// docs/api.md names these routes but not the shape of their items. The shapes
// below mirror internal/model/types.go.
// ---------------------------------------------------------------------------

/** `sender` is an address or `@domain`: only for what comes in mails from there. Empty: for all files. */
export type PdfPassword = { id: string; tenantId: string; label: string; sender: string; createdAt: string }
/** `others`: how many more documents the password opened. */
export type Unlocked = { document: DocumentDetail; others: number }
/** `lastStatus` is the HTTP status of the last delivery, 0 if there was no answer. */
/** Who set it up. It stops when this person no longer manages the tenant. `name` is empty for a disabled user. */
export type CreatedBy = { id: string; name: string } | null
export type Webhook = { id: string; tenantId: string; url: string; enabled: boolean; lastStatus: number | null; lastAt: string | null; createdBy: CreatedBy }
export type Export = {
  id: string
  tenantId: string
  format: 'zip' | 'tar' | 'iso'
  state: 'queued' | 'running' | 'done' | 'failed'
  error?: string
  /** The years are those of the documents in it, null if there are none. */
  volumes: { n: number; filename: string; size: number; fromYear: number | null; toYear: number | null }[]
  createdAt: string
  finishedAt: string | null
}
export type ExportInput = Pick<Export, 'tenantId' | 'format'> & { volumeSize?: number; byYear?: boolean }
/** `token` is only in the answer to POST. */
/** An app that asks for access. A stranger chose its name; `host` is where the browser goes back to. */
export type ConnectingApp = { name: string; host: string; device: boolean; describedAt?: string }
/** Either somebody asks, or the browser has to go to `redirect`. */
export type ConnectRequest = { app?: ConnectingApp; redirect?: string }
/** `tenants: null` means all. */
export type ConnectedApp = { id: string; name: string; host: string; tenants: string[] | null; connectedAt: string; lastUsedAt: string | null }
export type ApiToken = { id: string; name: string; token?: string; createdAt: string; expiresAt: string | null; lastUsedAt: string | null; /** by a restore, until somebody switches it on again */ off: boolean }
export type CalendarToken = { url: string; /** by a restore, until somebody switches it on again */ off: boolean }
export type RecoveryKey = { id: string; name: string; createdAt: string; /** when somebody typed it in again */ confirmedAt: string | null }
/** `text` is in the answer to the request that made the key, and nowhere else. Never store it, also not in a cache. */
export type NewRecoveryKey = RecoveryKey & { text?: string }
export type BackupFinding = { what: 'store' | 'lock' | 'delete' | 'shorten' | 'weaken' | 'overwrite' | 'hide' | 'parts' | 'extend'; ok: boolean; detail?: string }
export type BackupTest = {
  at: string
  works: boolean
  locks: boolean
  /** Nothing that is locked could be deleted or changed. */
  holds: boolean
  extends: boolean
  /** The access key can delete at once what has no lock, or one that has ended. */
  deletes: boolean
  unclear?: boolean
  findings: BackupFinding[]
}
export type BackupPlace = { endpoint: string; region: string; bucket: string; prefix: string; virtualHost: boolean; private?: boolean }
export type BackupTarget = {
  id: string
  name: string
  place: BackupPlace
  enabled: boolean
  allowUnlocked: boolean
  lockDays: number
  yearLockDays: number | null
  keepDaily: number
  keepWeekly: number
  keepMonthly: number
  hour: number
  createdAt: string
  test: BackupTest | null
  protected: boolean
  /** The test was repeated some time after the setup. Call nothing safe before. */
  settled: boolean
  shortestLock: string | null
  running: boolean
  progress: { phase: 'files' | 'tables' | 'upload' | 'archive' | 'finish' | 'check'; done: number; total: number; at: string } | null
  /** Somebody wants a snapshot, and no worker has started it yet. */
  requested: boolean
  lastOkAt: string | null
  lastError: string | null
  lastErrorAt: string | null
  nextTryAt: string | null
  checkedAt: string | null
  provedAt: string | null
  problems: { check: 'missing' | 'hidden' | 'changed' | 'lock' | 'settings' | 'unusual'; detail: string }[]
  /** Null could not be read. `cleanupDays: 0`: nothing deletes old versions. */
  settings: { versioning: boolean | null; objectLock: boolean | null; cleanupDays: number | null; deletesVisible: boolean | null } | null
  snapshots: number
  bytes: number
}
export type BackupTargetInput = { name: string; place: Pick<BackupPlace, 'endpoint' | 'region' | 'bucket'> & { virtualHost?: boolean }; accessKeyId: string; secretAccessKey: string; cleanupDays?: number }
export type BackupSnapshot = {
  id: string
  createdAt: string
  yearly: boolean
  bytes: number
  addedBytes: number
  documents: number
  files: number
  damaged: number
  unusual: string | null
  bad: boolean
  lockedUntil: string | null
  checkedAt: string | null
  provedAt: string | null
}
export type BackupStatus = {
  /** What an admin has to hear, until it is solved. */
  notice: '' | 'restored' | 'none' | 'late' | 'problem'
  keys: RecoveryKey[]
  /** Two keys were typed in again. Before that nothing is backed up. */
  ready: boolean
  /** There should be a backup. */
  expected: boolean
  targets: BackupTarget[]
  restored: { to: string; restoredAt: string; resumedAt: string | null } | null
}
/** Who has access after a restore, so that somebody sees what had been ended since the backup. */
export type BackupReview = {
  to: string
  people: { name: string; email: string; admin: boolean; blocked: boolean }[]
  members: { archive: string; name: string; role: Role; pending: boolean }[]
  shares: { from: string; to: string; documents: number; groups: number }[]
}
export type AdminUser = {
  id: string
  name: string
  email: string
  isAdmin: boolean
  disabled: boolean
  hasOidc: boolean
  hasLocal: boolean
  tenantId: string
  createdAt: string
  /** Set while nobody has let this person in; `disabled` is true then, too. */
  waitingSince: string | null
  /** The sign-on service decides about the approval. */
  byGroup: boolean
  /** May use AI at the cost of the installation. */
  aiAllowed: boolean
  /** Until when they have to sign in again, or everything of theirs rests. */
  signInBy: string | null
}
/** A group that is set decides instead of the admins. */
export type AccessSettings = { newAccounts: 'wait' | 'start'; approvedGroup: string; aiGroup: string }
export type Waiting = { waiting: boolean; name: string; email: string; admins: string[]; byGroup: boolean }
export type AdminStatus = {
  version: string
  ocrProvider: 'mistral' | 'tesseract'
  ai: boolean
  /** Keys: chat, extract, sort, embed, ocr. */
  models: Record<string, string>
  /** How much the models think. Keys: chat, extract, sort. */
  efforts: Record<string, string>
  documents: Partial<Record<DocStatus, number>>
  jobs: { kind: string; state: Job['state']; count: number; oldestSeconds: number }[]
  blobBytes: number
  blobCount: number
}

/** The secret is only in the answer to POST. */
export type WebhookCreated = Webhook & { secret: string }
export type Firefly = { enabled: boolean; baseUrl: string; hasToken: boolean; createdBy: CreatedBy }
/** Without `token` the server keeps the old one. */
/** A transaction that may belong to a document. */
export type FireflySuggestion = {
  id: string
  documentId: string
  documentTitle: string
  transactionId: string
  title: string
  counterparty: string
  amount: string
  currency: string
  date: string
  confidence: number
  url: string
}
export type FireflyInput = Pick<Firefly, 'enabled' | 'baseUrl'> & { token?: string }
