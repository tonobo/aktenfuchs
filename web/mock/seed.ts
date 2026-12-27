import { backupTarget, snapshot, type BackupDb } from './backup.ts'
import type * as T from '../src/api/types'
import type { Letter } from './files'

/**
 * Invented household. Every person, company, address and number is made up.
 * Dates are relative to the start of the server, so deadlines stay current.
 */
export type Db = {
  signedIn: boolean
  /** The signed-in person still has to be let in. */
  waiting: boolean
  access: T.AccessSettings
  user: T.User
  password: string
  tenants: T.Tenant[]
  invitations: T.Tenant[]
  directory: T.Directory
  documents: T.DocumentDetail[]
  letters: Map<string, Letter>
  tags: T.Tag[]
  correspondents: T.Correspondent[]
  categories: T.Category[]
  shares: T.Share[]
  handovers: T.Handover[]
  channels: T.Channel[]
  pdfPasswords: T.PdfPassword[]
  chats: T.ChatDetail[]
  deadlines: T.Deadline[]
  tips: T.Tip[]
  stacks: T.Stacks
  duplicates: T.DuplicateProposal[]
  jobs: T.Job[]
  webhooks: T.Webhook[]
  pushEndpoints: string[]
  firefly: Map<string, T.Firefly>
  fireflySuggestions: T.FireflySuggestion[]
  exports: T.Export[]
  adminUsers: T.AdminUser[]
  ai: Omit<T.AiCosts, 'spent'>
  apiTokens: T.ApiToken[]
  connectedApps: T.ConnectedApp[]
  calendar: T.CalendarToken
  restoredTo: string | null
  backup: BackupDb
}

let serial = 0
export const newId = () => `0198c0de-0000-7000-8000-${(++serial).toString(16).padStart(12, '0')}`

const DAY = 86_400_000
export const isoDay = (offset: number) => new Date(Date.now() + offset * DAY).toISOString().slice(0, 10)
const at = (hoursAgo: number) => new Date(Date.now() - hoursAgo * 3_600_000).toISOString()

/** Mail reception of this server, the same for every address. */
export const SMTP = { smtpHost: 'post.example.org', smtpPort: 465, smtpSecurity: 'tls' }

export const FEATURES: T.Me['features'] = { ai: true, ocr: true, push: false, vapidPublicKey: 'mock', scan: true, mail: true, connect: true }

const CATEGORY_KEYS: [string, string, string][] = [
  ['electricity', 'Strom', '#d99a1c'],
  ['heating', 'Gas/Heizung', '#c2562d'],
  ['water', 'Wasser', '#3b82a0'],
  ['telecom', 'Internet/Telefon', '#5b6fb5'],
  ['insurance', 'Versicherung', '#2f7d64'],
  ['housing', 'Miete/Wohnen', '#8a6a4a'],
  ['craftsmen', 'Handwerker', '#7a7f3a'],
  ['health', 'Gesundheit', '#b8496b'],
  ['shopping', 'Einkauf', '#8a5aa8'],
  ['tax', 'Steuer', '#5f6b66'],
  ['other', 'Sonstiges', '#93897b'],
]

export function createDb(): Db {
  serial = 0
  const ids = {
    mara: newId(), jannis: newId(), lotte: newId(), studio: newId(), parents: newId(), house: newId(),
    userMara: newId(), userJannis: newId(), userOma: newId(), oma: newId(), club: newId(),
  }
  const mara: T.Member = { userId: ids.userMara, name: 'Mara Winterfeld', email: 'mara@example.org', role: 'admin', pending: false }
  const jannis: T.Member = { userId: ids.userJannis, name: 'Jannis Winterfeld', email: 'jannis@example.org', role: 'admin', pending: false }
  const greta: T.Member = { userId: ids.userOma, name: 'Greta Sommer', email: 'greta@example.org', role: 'viewer', pending: true }

  const tenants: T.Tenant[] = [
    { id: ids.mara, kind: 'person', name: 'Mara Winterfeld', color: '#d9571c', role: 'admin', hasLogin: true, aiPolicyDefault: 'standard', members: [mara] },
    { id: ids.lotte, kind: 'person', name: 'Lotte Winterfeld', color: '#3b82a0', role: 'admin', hasLogin: false, aiPolicyDefault: 'standard', members: [mara, jannis] },
    { id: ids.studio, kind: 'business', name: 'Keramikwerkstatt Winterfeld', color: '#7d5ba6', role: 'admin', hasLogin: false, aiPolicyDefault: 'standard', members: [mara] },
    { id: ids.club, kind: 'business', name: 'Gartenverein Sonnenhang', color: '#5f7f2e', role: 'viewer', hasLogin: false, aiPolicyDefault: 'standard', members: [{ ...mara, role: 'viewer' }, { userId: newId(), name: 'Erik Sonnhang', email: 'erik@example.org', role: 'admin', pending: false }] },
    { id: ids.parents, kind: 'virtual', name: 'Eltern', color: '#2f7d64', role: 'admin', hasLogin: false, aiPolicyDefault: 'standard', members: [mara, jannis, greta] },
  ]
  const invitations: T.Tenant[] = [
    { id: ids.house, kind: 'virtual', name: 'Hausgemeinschaft Lindenhof', color: '#b58a1b', role: null, hasLogin: false, aiPolicyDefault: 'standard' },
  ]
  const nameOf = (id: string) => (id === ids.jannis ? 'Jannis Winterfeld' : (tenants.find((t) => t.id === id)?.name ?? ''))

  const owners = [ids.mara, ids.lotte, ids.studio]
  const categories: T.Category[] = owners.flatMap((tenantId) =>
    CATEGORY_KEYS.map(([key, name, color]) => ({ id: newId(), tenantId, key, name, color })),
  )
  const category = (tenantId: string, key: string) => {
    const c = categories.find((x) => x.tenantId === tenantId && x.key === key)
    const name = CATEGORY_KEYS.find((x) => x[0] === key)?.[1] ?? key
    return { id: c?.id ?? null, name: c?.name ?? name, key }
  }

  const tags: T.Tag[] = []
  const tag = (tenantId: string, name: string, color = '#5f6b66', parent?: T.Tag): T.Tag => {
    const found = tags.find((t) => t.tenantId === tenantId && t.name === name)
    if (found) return found
    const t: T.Tag = { id: newId(), tenantId, name, color, parentId: parent?.id ?? null, documentCount: 0 }
    tags.push(t)
    return t
  }
  const home = tag(ids.mara, 'Wohnung', '#8a6a4a')
  tag(ids.mara, 'Nebenkosten', '#b58a1b', home)
  tag(ids.mara, 'Steuer 2026', '#2f7d64')
  tag(ids.mara, 'Garantie', '#5b6fb5')
  tag(ids.mara, 'Vertrag', '#7d5ba6')
  tag(ids.mara, 'Auto', '#3b82a0')
  tag(ids.lotte, 'Schule', '#3b82a0')
  tag(ids.lotte, 'Arzt', '#b8496b')
  tag(ids.studio, 'Material', '#7d5ba6')
  tag(ids.studio, 'Ausgangsrechnung', '#d9571c')

  const correspondents: T.Correspondent[] = []
  const correspondent = (tenantId: string, name: string) => {
    let c = correspondents.find((x) => x.tenantId === tenantId && x.name === name)
    if (!c) {
      const slug = name.toLowerCase().replace(/[^a-z]+/g, '-').replace(/^-|-$/g, '')
      c = { id: newId(), tenantId, name, aliases: [], emailDomains: [`${slug}.example.org`], ibans: [], documentCount: 0 }
      correspondents.push(c)
    }
    return c
  }

  const channels: T.Channel[] = [
    { id: newId(), tenantId: ids.mara, kind: 'upload', name: 'Upload', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: {}, lastOkAt: at(5), lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.mara, kind: 'smtp', name: 'Rechnungen', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'confident', config: { address: 'rechnung-mara@post.example.org', allowedSenders: ['*@example.org'], username: 'rechnung-mara@post.example.org', hasPassword: true, ...SMTP }, lastOkAt: at(2), lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.mara, kind: 'smtp', name: 'Privat, ohne KI', enabled: true, aiPolicy: 'none', defaultTagIds: [], autoFile: 'off', config: { address: 'privat-mara@post.example.org', allowedSenders: [], username: 'privat-mara@post.example.org', hasPassword: true, ...SMTP }, lastOkAt: at(80), lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.mara, kind: 'imap', name: 'Postfach', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: { host: 'imap.gmail.com', port: 993, username: 'mara@example.org', folder: 'Belege', keyword: 'aktenfuchs', sinceDays: 30, hasPassword: false, auth: 'google', provider: 'gmail' }, lastOkAt: at(30), lastError: 'The sign-in at Google has ended.', problem: 'login_expired', mine: true },
    { id: newId(), tenantId: ids.mara, kind: 'escl', name: 'Drucker im Flur', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: { url: 'http://printer.example.org/eSCL' }, lastOkAt: at(50), lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.lotte, kind: 'upload', name: 'Upload', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: {}, lastOkAt: null, lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.studio, kind: 'upload', name: 'Upload', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: {}, lastOkAt: at(200), lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.studio, kind: 'jmap', name: 'Werkstatt-Postfach', enabled: true, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'confident', config: { url: 'https://mail.example.org/.well-known/jmap', username: 'werkstatt@example.org', keyword: 'aktenfuchs', hasPassword: true }, lastOkAt: at(1), lastError: null, problem: null, mine: true },
    { id: newId(), tenantId: ids.studio, kind: 'watch', name: 'Scan-Ordner', enabled: false, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'off', config: { path: 'werkstatt' }, lastOkAt: at(900), lastError: null, problem: null, mine: false },
    { id: newId(), tenantId: ids.mara, kind: 'import', name: 'Umzug aus dem alten Archiv', enabled: false, aiPolicy: 'standard', defaultTagIds: [], autoFile: 'always', config: {}, lastOkAt: at(2400), lastError: null, problem: null, mine: false },
  ]
  const channelOf = (kind: T.Channel['kind']) => channels.find((c) => c.kind === kind)

  const documents: T.DocumentDetail[] = []
  const letters = new Map<string, Letter>()

  type Draft = {
    tenant?: string
    title: string
    from?: string
    day?: number | null
    added?: number
    status?: T.DocStatus
    cat?: string
    tags?: string[]
    suggested?: string[]
    facts?: [string, T.Fact['type'], string, number?][]
    via?: T.Document['source']['kind']
    pages?: number
    lang?: 'de' | 'en' | null
    body: string[]
    rows?: [string, string][]
    more?: Partial<T.DocumentDetail>
  }

  const add = (d: Draft): T.DocumentDetail => {
    const tenantId = d.tenant ?? ids.mara
    const mine = owners.includes(tenantId)
    const c = d.from ? (mine ? correspondent(tenantId, d.from) : { id: null, name: d.from }) : null
    const docTags = (d.tags ?? []).map((n) => tag(tenantId, n))
    if (d.status !== 'trashed') {
      for (const t of docTags) t.documentCount = (t.documentCount ?? 0) + 1
      if (c && 'documentCount' in c) c.documentCount = (c.documentCount ?? 0) + 1
    }
    const kind = d.via ?? 'upload'
    const channel = kind === 'mail' ? channelOf('imap') : kind === 'smtp' ? channelOf('smtp') : kind === 'escl' ? channelOf('escl') : undefined
    const added = d.added ?? Math.max(1, -(d.day ?? 0) * 24 - 30)
    const size = 48_000 + ((documents.length * 73_211) % 900_000)
    const id = newId()
    const slug = d.title.toLowerCase().replace(/[^a-z0-9äöüß]+/g, '-')
    const mime = d.more?.mime ?? (kind === 'camera' ? 'image/jpeg' : 'application/pdf')
    const doc: T.DocumentDetail = {
      id,
      tenantId,
      tenantName: nameOf(tenantId),
      title: d.title,
      docDate: d.day === null || d.day === undefined ? null : isoDay(d.day),
      addedAt: at(added),
      status: d.status ?? 'filed',
      aiPolicy: 'standard',
      lang: d.lang === undefined ? 'de' : d.lang,
      pageCount: d.pages ?? 1,
      mime,
      size,
      correspondent: c && { id: c.id, name: c.name },
      category: d.cat ? category(tenantId, d.cat) : null,
      tags: docTags,
      suggestedTags: (d.suggested ?? []).map((n) => tag(tenantId, n)),
      facts: (d.facts ?? []).map(([key, type, value, confidence]) => ({
        id: newId(), key, type, value, ...(type === 'money' ? { currency: 'EUR' } : {}), source: 'ai', confidence: confidence ?? 0.96,
      })),
      source: {
        kind,
        ...(channel ? { channelId: channel.id, channelName: channel.name } : {}),
        ...(kind === 'mail' || kind === 'smtp'
          ? { from: `service@${(d.from ?? 'absender').toLowerCase().replace(/[^a-z]+/g, '-')}.example.org`, subject: d.title, messageId: `<${id}@example.org>` }
          : {}),
      },
      access: { owner: mine, canEdit: mine, sharedVia: [] },
      hasEInvoice: false,
      missingAttachment: false,
      suggestions: [],
      files: [
        { role: 'original', mime, size, filename: `${slug}.${mime === 'image/jpeg' ? 'jpg' : 'pdf'}`, version: 1, own: false },
        { role: 'archive', mime: 'application/pdf', size: Math.round(size * 0.8), filename: `${slug}.pdf`, version: 1, own: mime !== 'application/pdf' },
        { role: 'thumbnail', mime: 'image/svg+xml', size: 9_000, filename: `${slug}.svg`, version: 1, own: false },
      ],
      links: [],
      madeOf: [],
      partOf: null,
      duplicates: [],
      shares: [],
      history: [{ at: at(added), actor: kind === 'upload' || kind === 'camera' ? mara.name : 'aktenfuchs', action: 'created', detail: { source: kind } }],
      ...d.more,
    }
    if (doc.status === 'filed') doc.history.unshift({ at: at(Math.max(0.5, added - 1)), actor: mara.name, action: 'filed', detail: {} })
    documents.push(doc)
    letters.set(id, { accent: ['#d9571c', '#2f7d64', '#3b82a0', '#7d5ba6', '#b58a1b'][documents.length % 5] ?? '#2f7d64', body: d.body, rows: d.rows })
    return doc
  }

  // ----- inbox: one document for every case the pages must handle -----
  add({
    title: 'Stromrechnung November', from: 'Stadtwerke Falkenbrück', day: -6, added: 2, status: 'inbox', cat: 'electricity', via: 'smtp', pages: 2,
    suggested: ['Nebenkosten'],
    facts: [['gross', 'money', '89.90'], ['net', 'money', '75.55'], ['tax', 'money', '14.35'], ['due_date', 'date', isoDay(9)], ['invoice_number', 'text', 'SF-2026-118204'], ['iban', 'iban', 'DE02120300000000202051'], ['customer_number', 'text', '4471 902']],
    body: ['Guten Tag Mara Winterfeld,', 'für den Zeitraum vom 1. bis 30. November berechnen wir Ihnen 246 kWh Strom im Tarif Falkenstrom Natur.'],
    rows: [['Arbeitspreis 246 kWh', '71,34 EUR'], ['Grundpreis', '4,21 EUR'], ['Umsatzsteuer 19 %', '14,35 EUR']],
    more: { suggestions: [{ kind: 'share', tenantId: ids.parents, tenantName: 'Eltern', reason: 'named_person' }] },
  })
  add({
    tenant: ids.mara, title: 'Einladung zum Elternabend', from: 'Grundschule am Weiher', day: -2, added: 5, status: 'inbox', via: 'camera',
    suggested: ['Schule'],
    body: ['Liebe Eltern der Klasse 2b,', 'wir laden Sie herzlich zum Elternabend ein. Es geht um die Klassenfahrt im Mai und die Schwimmtage.'],
    more: { suggestions: [{ kind: 'owner', tenantId: ids.lotte, tenantName: 'Lotte Winterfeld', reason: 'named_person' }] },
  })
  add({
    title: 'Rechnung Spülmaschine Lindal 60', from: 'Elektro Habermann', day: -4, added: 8, status: 'inbox', cat: 'shopping', via: 'mail', pages: 2,
    suggested: ['Garantie'],
    facts: [['gross', 'money', '649.00', 1], ['net', 'money', '545.38', 1], ['tax', 'money', '103.62', 1], ['invoice_number', 'text', 'EH-90311', 1], ['warranty_until', 'date', isoDay(726), 0.71]],
    body: ['Vielen Dank für Ihren Einkauf.', 'Auf das Gerät gewähren wir zwei Jahre Garantie ab Kaufdatum. Bitte bewahren Sie diese Rechnung auf.'],
    rows: [['Spülmaschine Lindal 60, weiß', '599,00 EUR'], ['Lieferung und Anschluss', '50,00 EUR']],
    more: { hasEInvoice: true },
  }).files.push({ role: 'rendered', mime: 'text/html', size: 6_200, filename: 'rechnung.html', version: 1, own: false })
  add({
    title: 'Ihre neue Abrechnung ist da', from: 'Funkwerk Telefon', day: -1, added: 11, status: 'inbox', cat: 'telecom', via: 'mail',
    body: ['Ihre Abrechnung steht im Kundenportal bereit.', 'Melden Sie sich an, um das Dokument herunterzuladen.'],
    more: { missingAttachment: true, mime: 'message/rfc822' },
  }).files.push({ role: 'rendered', mime: 'text/html', size: 2_100, filename: 'mail.html', version: 1, own: false })
  add({
    title: 'befund_2026_scan', day: null, added: 26, status: 'inbox', via: 'smtp', lang: 'de', pages: 3,
    body: ['Sehr geehrte Frau Winterfeld,', 'anbei erhalten Sie den Befund Ihrer Untersuchung.'],
    more: { aiPolicy: 'none' },
  })
  add({
    title: 'Kontoauszug 11/2026', day: null, added: 28, status: 'inbox', via: 'upload', lang: null, pages: 0,
    body: [''],
    more: { processing: { step: 'decrypt', error: 'pdf_encrypted' } },
  })
  add({
    title: 'Conference ticket and invoice', from: 'Harbour Craft Fair Ltd', day: -9, added: 30, status: 'inbox', tenant: ids.studio, via: 'mail', lang: 'en', cat: 'other',
    facts: [['gross', 'money', '240.00', 0.62], ['due_date', 'date', isoDay(5), 0.58], ['invoice_number', 'text', 'HCF-0291']],
    body: ['Dear Mara Winterfeld,', 'thank you for booking a stand at the Harbour Craft Fair. Your ticket covers both days and one table.'],
    rows: [['Stand, two days', '200.00 EUR'], ['Table hire', '40.00 EUR']],
    more: { suggestions: [{ kind: 'auto_file_skipped', reason: 'low_confidence' }] },
  })
  add({ title: 'scan_0042.pdf', day: null, added: 0.01, status: 'processing', via: 'escl', lang: null, pages: 4, body: ['Texterkennung läuft'], more: { processing: { step: 'ocr' } } })
  add({ title: 'IMG_2291.jpg', day: null, added: 0.02, status: 'processing', via: 'camera', lang: null, body: ['Texterkennung läuft'], more: { processing: { step: 'classify' } } })

  // ----- archive -----
  const kfz = add({
    title: 'Kfz-Versicherung, Beitragsrechnung 2027', from: 'Kranich Versicherung', day: -18, cat: 'insurance', tags: ['Auto', 'Vertrag'], via: 'mail', pages: 3,
    facts: [['gross', 'money', '412.60'], ['due_date', 'date', isoDay(6)], ['invoice_number', 'text', 'KV-77120-27'], ['cancel_by', 'date', isoDay(34)], ['contract_end', 'date', isoDay(64)], ['notice_period_days', 'number', '30']],
    body: ['Guten Tag,', 'Ihr Beitrag für das Versicherungsjahr 2027 beträgt 412,60 EUR. Sie können den Vertrag mit einer Frist von 30 Tagen zum Ende des Versicherungsjahres kündigen.'],
    rows: [['Haftpflicht', '268,20 EUR'], ['Teilkasko', '144,40 EUR']],
  })
  const lease = add({
    title: 'Mietvertrag Ahornallee 12', from: 'Hausverwaltung Reuter', day: -1510, added: 2380, cat: 'housing', tags: ['Wohnung', 'Vertrag'], via: 'import', pages: 14,
    facts: [['notice_period_days', 'number', '90'], ['gross', 'money', '1180.00']],
    body: ['Zwischen der Hausverwaltung Reuter und Mara und Jannis Winterfeld wird folgender Mietvertrag geschlossen.', 'Das Mietverhältnis ist unbefristet. Die Kündigungsfrist beträgt drei Monate.'],
  })
  const costs = add({
    title: 'Nebenkostenabrechnung 2025', from: 'Hausverwaltung Reuter', day: -96, cat: 'housing', tags: ['Wohnung', 'Nebenkosten'], via: 'escl', pages: 5,
    facts: [['gross', 'money', '214.37'], ['due_date', 'date', isoDay(-60)]],
    body: ['Sehr geehrte Familie Winterfeld,', 'die Abrechnung der Betriebskosten für 2025 ergibt eine Nachzahlung von 214,37 EUR.'],
    rows: [['Heizung und Warmwasser', '1.102,18 EUR'], ['Hausreinigung', '288,00 EUR'], ['Vorauszahlungen', '-1.175,81 EUR']],
  })
  const again = add({
    title: 'Scan Nebenkosten', from: 'Hausverwaltung Reuter', day: -96, added: 70, cat: 'housing', via: 'camera', pages: 5,
    facts: [['gross', 'money', '214.37']],
    body: ['Sehr geehrte Familie Winterfeld,', 'die Abrechnung der Betriebskosten für 2025 ergibt eine Nachzahlung von 214,37 EUR.'],
  })
  add({
    title: 'Steuerbescheid 2025', from: 'Finanzamt Falkenbrück', day: -41, cat: 'tax', tags: ['Steuer 2026'], via: 'camera', pages: 6,
    facts: [['due_date', 'date', isoDay(-10)]],
    body: ['Bescheid über Einkommensteuer für 2025.', 'Die Erstattung in Höhe von 386,00 EUR wird auf Ihr Konto überwiesen.'],
  })
  add({
    title: 'Garantieschein Waschmaschine Norda W7', from: 'Elektro Habermann', day: -460, cat: 'shopping', tags: ['Garantie'], via: 'camera',
    facts: [['gross', 'money', '529.00'], ['warranty_until', 'date', isoDay(22)]],
    body: ['Für die Waschmaschine Norda W7 gilt eine Garantie von zwei Jahren ab dem Kaufdatum.'],
  })
  add({
    title: 'Arztbrief Kardiologie', day: -120, tags: [], via: 'smtp', pages: 2, cat: 'health',
    body: ['Sehr geehrte Frau Winterfeld,', 'die Untersuchung ergab einen altersgerechten Normalbefund.'],
    more: { aiPolicy: 'none' },
  })
  add({
    title: 'Impfausweis', tenant: ids.lotte, from: 'Kinderarztpraxis Am Markt', day: -300, tags: ['Arzt'], cat: 'health', via: 'camera', pages: 2,
    body: ['Internationaler Impfausweis für Lotte Winterfeld.'],
  })
  add({
    title: 'Halbjahreszeugnis Klasse 2', tenant: ids.lotte, from: 'Grundschule am Weiher', day: -325, tags: ['Schule'], via: 'escl', pages: 2,
    body: ['Lotte arbeitet aufmerksam mit und erzählt gern eigene Geschichten.'],
  })
  add({
    title: 'Jahresbeitrag Musikschule', tenant: ids.lotte, from: 'Musikschule Falkenbrück', day: -52, tags: ['Schule'], cat: 'other', via: 'mail',
    facts: [['gross', 'money', '348.00'], ['due_date', 'date', isoDay(2)], ['cancel_by', 'date', isoDay(58)]],
    body: ['für den Unterricht im Fach Violine berechnen wir den Jahresbeitrag.'], rows: [['Violine, Einzelunterricht', '348,00 EUR']],
  })
  for (const [i, [title, amount]] of ([['Steinzeugton und Glasuren', '386.42'], ['Ersatzteile Brennofen', '212.10'], ['Versandkartons', '94.80'], ['Standmiete Töpfermarkt', '165.00']] as const).entries()) {
    add({
      title, tenant: ids.studio, from: i === 3 ? 'Kulturamt Falkenbrück' : i === 2 ? 'Karton Petersen' : 'Tonhandel Ebersbach', day: -20 - i * 47, tags: ['Material'], cat: i === 3 ? 'other' : 'shopping', via: 'mail',
      facts: [['gross', 'money', amount], ['invoice_number', 'text', `R-${5500 + i * 17}`]],
      body: ['wir danken für Ihren Auftrag und berechnen wie folgt.'], rows: [[title, `${amount.replace('.', ',')} EUR`]],
      more: { hasEInvoice: i < 2 },
    })
  }
  add({ title: 'Working from the kiln: safety manual', tenant: ids.studio, from: 'Emberline Kilns', day: -210, lang: 'en', via: 'upload', pages: 24, body: ['Read this manual before the first firing. Keep the kiln at least 50 cm away from walls.'] })

  add({
    title: 'Quittung Flohmarkt', day: -75, via: 'camera',
    facts: [['gross', 'money', '38.00']],
    body: ['Kinderfahrrad, gebraucht. Betrag bar erhalten.'],
  })

  // Monthly bills give the statistics a shape and the archive more than one page.
  for (let m = 1; m <= 13; m++) {
    const winter = 1 + 0.35 * Math.cos(((new Date().getMonth() - m) * Math.PI) / 6)
    const amount = (74 * winter + ((m * 37) % 9)).toFixed(2)
    if (m > 1) {
      add({
        title: `Stromrechnung ${monthName(m)}`, from: 'Stadtwerke Falkenbrück', day: -m * 30 - 6, cat: 'electricity', tags: ['Nebenkosten'], via: 'smtp', pages: 2,
        facts: [['gross', 'money', amount], ['due_date', 'date', isoDay(-m * 30 + 9)], ['invoice_number', 'text', `SF-2026-${118204 - m * 911}`]],
        body: ['für den letzten Monat berechnen wir Ihnen Ihren Stromverbrauch im Tarif Falkenstrom Natur.'], rows: [['Stromverbrauch', `${amount.replace('.', ',')} EUR`]],
      })
    }
    add({
      title: `Internet und Telefon ${monthName(m)}`, from: 'Funkwerk Telefon', day: -m * 30 - 2, cat: 'telecom', via: 'mail',
      facts: [['gross', 'money', m > 7 ? '34.95' : '39.95'], ['invoice_number', 'text', `FW-${44100 + m}`]],
      body: ['Ihre monatliche Abrechnung für Funkwerk Zuhause 250.'], rows: [['Funkwerk Zuhause 250', m > 7 ? '34,95 EUR' : '39,95 EUR']],
    })
    if (m % 3 === 0) {
      add({
        title: `Kfz-Werkstatt, Auftrag ${800 + m}`, from: 'Werkstatt Olsen', day: -m * 30 - 11, cat: 'craftsmen', tags: ['Auto'], via: 'camera',
        facts: [['gross', 'money', (120 + m * 31.4).toFixed(2)]], body: ['Inspektion und Kleinteile wie besprochen.'],
      })
      add({
        title: `Zahnreinigung ${monthName(m)}`, from: 'Zahnarztpraxis Birkenhain', day: -m * 30 - 16, cat: 'health', via: 'escl',
        facts: [['gross', 'money', '98.00']], body: ['professionelle Zahnreinigung nach GOZ.'],
      })
    }
  }

  // Facts come from different sources, and the pages show which.
  for (const d of documents) {
    if (d.hasEInvoice) for (const f of d.facts) if (f.key !== 'warranty_until') Object.assign(f, { source: 'einvoice', confidence: 1 })
  }
  for (const f of lease.facts) Object.assign(f, { source: 'user', confidence: 1 })
  for (const f of costs.facts) Object.assign(f, { source: 'local', confidence: 0.6 })

  // ----- shared by others -----
  const trip = add({
    title: 'Buchungsbestätigung Ferienhaus Dünenweg', tenant: ids.jannis, from: 'Küstenquartiere', day: -14, via: 'mail', pages: 2, cat: 'other',
    facts: [['gross', 'money', '870.00'], ['due_date', 'date', isoDay(19)]],
    body: ['Hallo Jannis Winterfeld,', 'wir freuen uns, dass Sie im Juli eine Woche bei uns verbringen.'], rows: [['7 Nächte Dünenweg 4', '870,00 EUR']],
  })
  const liability = add({
    title: 'Haftpflichtversicherung Familie', tenant: ids.jannis, from: 'Kranich Versicherung', day: -70, via: 'upload', pages: 8, cat: 'insurance',
    facts: [['gross', 'money', '74.90'], ['cancel_by', 'date', isoDay(120)]],
    body: ['Versicherungsschein zur privaten Haftpflichtversicherung für die ganze Familie.'],
  })
  add({ title: 'Prospekt Gartenmöbel', from: 'Möbelhaus Tannert', day: -33, status: 'trashed', via: 'mail', body: ['Unsere Angebote für den Frühling.'] })
  add({ title: 'Doppelter Scan', day: -50, status: 'trashed', via: 'escl', body: ['Seite leer.'] })

  const shares: T.Share[] = []
  const share = (subject: T.Share['subject'], subjectId: string, subjectName: string, owner: string, permission: T.Share['permission'], days: number) => {
    const s: T.Share = { id: newId(), subject, subjectId, subjectName, ownerTenantId: owner, targetTenantId: ids.parents, targetName: 'Eltern', targetKind: 'virtual', permission, createdAt: at(days * 24) }
    shares.push(s)
    return s
  }
  for (const [doc, permission] of [[lease, 'read'], [trip, 'edit'], [liability, 'read'], [kfz, 'read']] as const) {
    const s = share('document', doc.id, doc.title, doc.tenantId, permission, 13)
    doc.shares.push(s)
    doc.access.sharedVia.push({ shareId: s.id, targetTenantId: s.targetTenantId, targetName: s.targetName })
    if (!doc.access.owner) doc.access.canEdit = permission === 'edit'
  }
  const extra = tag(ids.mara, 'Nebenkosten')
  const byTag = share('tag', extra.id, extra.name, ids.mara, 'read', 200)
  for (const doc of documents) {
    if (doc.tags.includes(extra)) doc.access.sharedVia.push({ shareId: byTag.id, targetTenantId: ids.parents, targetName: 'Eltern' })
  }

  costs.links.push(
    { id: newId(), kind: 'document', targetId: lease.id, title: lease.title },
    { id: newId(), kind: 'url', title: 'Kundenportal', url: 'https://portal.example.org/abrechnung' },
  )
  const dup = add({ title: 'Kfz-Versicherung (Kopie)', from: 'Kranich Versicherung', day: -18, added: 33, status: 'inbox', via: 'camera', pages: 3, cat: 'insurance', body: ['Ihr Beitrag für das Versicherungsjahr 2027.'] })

  const deadlines: T.Deadline[] = documents
    .filter((d) => d.status === 'filed' || d.status === 'inbox')
    .flatMap((d) =>
      d.facts
        .filter((f) => (f.key === 'due_date' || f.key === 'cancel_by' || f.key === 'warranty_until') && f.value > isoDay(-70))
        .map((f): T.Deadline => {
          const amount = f.key === 'due_date' ? d.facts.find((x) => x.key === 'gross') : undefined
          return {
            id: newId(), documentId: d.id, documentTitle: d.title, tenantId: d.tenantId,
            kind: f.key === 'due_date' ? 'due' : f.key === 'cancel_by' ? 'cancel_by' : 'warranty',
            date: f.value, ...(amount ? { amount: amount.value, currency: amount.currency } : {}), done: f.value < isoDay(-15),
          }
        }),
    )
  deadlines.push({ id: newId(), documentId: lease.id, documentTitle: lease.title, tenantId: ids.mara, kind: 'reminder', date: isoDay(12), done: false, note: 'Wegen Kellerraum nachfragen' })

  const [strom] = documents
  const dayText = (offset: number) => isoDay(offset).split('-').reverse().join('.')
  const named = (...titles: string[]) => titles.flatMap((t) => documents.filter((d) => d.title.startsWith(t)).slice(0, 1))
  const action = (kind: string, op: string, state: T.ChatAction['state'], summary: string, docs: T.Document[], more: Partial<T.ChatAction> = {}): T.ChatAction => ({
    id: newId(), kind, op, state, summary, documents: docs.slice(0, 5).map(({ id, title }) => ({ id, title })), count: docs.length, failed: [], canUndo: false, ask: ['delete', 'share'].includes(op), ...more,
  })
  const chats: T.ChatDetail[] = [
    {
      id: newId(), title: 'Stromkosten im letzten Jahr', tenantScope: null, documentId: null, mode: 'read', updatedAt: at(20),
      messages: [
        { id: newId(), role: 'user', content: 'Was haben wir im letzten Jahr für Strom bezahlt?', citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: at(20.1) },
        {
          id: newId(), role: 'assistant',
          content: 'In den letzten zwölf Monaten waren es **1.012,46 €**, verteilt auf zwölf Rechnungen der Stadtwerke Falkenbrück [1].\n\n- Teuerster Monat: Januar mit 99,90 €\n- Günstigster Monat: Juli mit 52,10 €\n\nDie Rechnung für November über 89,90 € liegt noch im Eingang [2].',
          citations: [
            { n: 1, documentId: documents.find((d) => d.title.startsWith('Stromrechnung') && d.status === 'filed')?.id ?? '', title: 'Stromrechnung', page: 1, available: true },
            { n: 2, documentId: strom?.id ?? '', title: 'Stromrechnung November', page: 1, available: true },
          ],
          toolCalls: [{ name: 'query_facts', summary: 'Summe der Rechnungen, Kategorie Strom' }], actions: [], excludedNoAi: 1, createdAt: at(20),
        },
      ],
    },
    {
      id: newId(), title: 'Garantie der Waschmaschine', tenantScope: ids.mara, documentId: null, mode: 'ask', updatedAt: at(170),
      messages: [
        { id: newId(), role: 'user', content: 'Wo ist der Garantieschein der Waschmaschine und wie lange gilt er noch?', citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: at(170.1) },
        {
          id: newId(), role: 'assistant', content: 'Der Garantieschein liegt im Archiv [1]. Die Garantie endet in etwa drei Wochen. Soll ich dich vorher erinnern?',
          citations: [{ n: 1, documentId: documents.find((d) => d.title.startsWith('Garantieschein'))?.id ?? '', title: 'Garantieschein Waschmaschine Norda W7', page: 1, available: true }],
          toolCalls: [{ name: 'search_documents', summary: 'Garantieschein Waschmaschine' }],
          actions: [action('set_reminder', 'create', 'open', `Erinnerung am ${dayText(15)} für „Garantieschein Waschmaschine Norda W7“: Garantie prüfen`, named('Garantieschein'))],
          excludedNoAi: 0, createdAt: at(170),
        },
      ],
    },
    {
      id: newId(), title: 'Kündigungsfrist Mietvertrag', tenantScope: null, documentId: lease.id, mode: 'read', updatedAt: at(900),
      messages: [
        { id: newId(), role: 'user', content: 'Welche Kündigungsfrist steht im Vertrag?', citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: at(900.1) },
        { id: newId(), role: 'assistant', content: 'Drei Monate, siehe Seite 1 [1]. Ein weiteres Dokument dazu wurde inzwischen gelöscht [2].', citations: [{ n: 1, documentId: lease.id, title: lease.title, page: 1, available: true }, { n: 2, documentId: newId(), title: 'Nachtrag Mietvertrag', page: null, available: false }], toolCalls: [{ name: 'get_document', summary: lease.title }], actions: [], excludedNoAi: 0, createdAt: at(900) },
      ],
    },
  ]

  chats.push({
    id: newId(), title: 'Belege für die Steuer', tenantScope: null, documentId: null, mode: 'read', updatedAt: at(3),
    messages: [
      { id: newId(), role: 'user', content: 'Markiere die Zahnreinigung für die Steuer.', citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: at(3.2) },
      {
        id: newId(), role: 'assistant', content: 'Ich habe eine passende Rechnung gefunden [1].',
        citations: [{ n: 1, documentId: documents.find((d) => d.title.startsWith('Zahnreinigung'))?.id ?? '', title: 'Zahnreinigung', page: 1, available: true }],
        toolCalls: [{ name: 'search_documents', summary: 'Zahnreinigung' }],
        // From before the chats had a mode.
        actions: [action('tag_document', '', 'done', 'Tag „Steuer 2026“ an Zahnreinigung', named('Zahnreinigung'))],
        excludedNoAi: 0, createdAt: at(3.1),
      },
      { id: newId(), role: 'user', content: 'Und die Belege aus der Werkstatt?', citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: at(3.05) },
      { id: newId(), role: 'assistant', content: '', citations: [], toolCalls: [], actions: [], excludedNoAi: 0, error: 'ai_unavailable', createdAt: at(3) },
    ],
  })

  const said = (role: T.ChatMessage['role'], content: string, hoursAgo: number, more: Partial<T.ChatMessage> = {}): T.ChatMessage => ({ id: newId(), role, content, citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: at(hoursAgo), ...more })
  const bills = documents.filter((d) => d.title.startsWith('Stromrechnung') && d.status === 'filed')
  chats.push(
    {
      id: newId(), title: 'Aufräumen im Archiv', tenantScope: null, documentId: null, mode: 'edit', updatedAt: at(30),
      messages: [
        said('user', 'Räum bitte die Stromrechnungen auf und erinnere mich an die Versicherung.', 31),
        said('assistant', 'Die Rechnungen haben jetzt ein Tag, und die Erinnerung steht. Bei zwei Rechnungen ging es nicht.', 30.9, {
          toolCalls: [{ name: 'search_documents', summary: 'Stromrechnung' }, { name: 'change_documents', summary: '' }, { name: 'set_reminder', summary: '' }],
          actions: [
            action('change_documents', 'tag', 'done', `Tag „Haushalt“ kommt an ${bills.length} Stromrechnungen.`, bills, { canUndo: true, failed: bills.slice(0, 2).map(({ id }) => ({ id, code: 'forbidden' })) }),
            action('set_reminder', 'create', 'done', `Erinnerung am ${dayText(20)} für „Kfz-Versicherung, Beitragsrechnung 2027“: Tarife vergleichen`, named('Kfz-Versicherung, Beitrag'), { canUndo: true }),
            action('arrange_pages', 'merge', 'running', '„Nebenkostenabrechnung 2025“ und „Scan Nebenkosten“ werden zu einem Dokument.', named('Nebenkostenabrechnung', 'Scan Nebenkosten')),
            action('file_documents', 'file', 'undone', '„Einladung zum Elternabend“ kommt ins Archiv.', named('Einladung')),
          ],
        }),
        said('user', 'Kann der Prospekt weg? Und Jannis braucht die Haftpflichtpolice nicht, aber die Nebenkosten.', 30.5),
        said('assistant', 'Dafür brauche ich dein Ja.', 30.4, {
          toolCalls: [{ name: 'list_trash', summary: '' }, { name: 'list_people', summary: '' }],
          actions: [
            action('remove_documents', 'trash', 'open', '„Conference ticket and invoice“ kommt in den Papierkorb.', named('Conference')),
            action('remove_documents', 'trash', 'open', '„Quittung Flohmarkt“ kommt in den Papierkorb.', named('Quittung Flohmarkt')),
            action('share_documents', 'share', 'open', 'Jannis Winterfeld sieht dann „Nebenkostenabrechnung 2025“.', named('Nebenkostenabrechnung')),
            action('remove_documents', 'delete', 'open', '„Doppelter Scan“ wird endgültig gelöscht. Das lässt sich nicht rückgängig machen.', named('Doppelter Scan')),
            // Its document has changed meanwhile, so a yes comes too late.
            action('change_documents', 'edit', 'open', 'Titel von „befund_2026_scan“ wird „Laborbefund“.', named('befund_2026')),
            action('process_documents', 'read_again', 'rejected', '„Arztbrief Kardiologie“ wird neu eingelesen.', named('Arztbrief')),
          ],
        }),
      ],
    },
    {
      id: newId(), title: 'Elternabend eintragen', tenantScope: null, documentId: null, mode: 'auto', updatedAt: at(40),
      messages: [said('user', 'Erinnere mich an den Elternabend.', 40, { actions: [action('set_reminder', 'create', 'done', `Erinnerung am ${dayText(3)} für „Einladung zum Elternabend“`, named('Einladung'), { canUndo: true })] })],
    },
  )

  const handovers: T.Handover[] = [
    { id: newId(), documentId: newId(), title: 'Rechnung Fahrradreparatur', fromTenantId: ids.jannis, fromName: 'Jannis Winterfeld', toTenantId: ids.mara, toName: 'Mara Winterfeld', createdAt: at(7) },
    { id: newId(), documentId: documents.find((d) => d.title === 'Kfz-Werkstatt, Auftrag 803')?.id ?? kfz.id, title: 'Kfz-Werkstatt, Auftrag 803', fromTenantId: ids.mara, fromName: 'Mara Winterfeld', toTenantId: ids.jannis, toName: 'Jannis Winterfeld', createdAt: at(40) },
  ]

  return {
    signedIn: true,
    waiting: false,
    access: { newAccounts: 'wait', approvedGroup: '', aiGroup: '' },
    user: { id: ids.userMara, name: mara.name, email: mara.email, locale: 'de', theme: 'system', mascot: 'full', isAdmin: true, personalTenantId: ids.mara },
    password: 'fuchsbau',
    tenants, invitations,
    directory: {
      users: [jannis, greta].map((m) => ({ id: m.userId, name: m.name })),
      tenants: [
        ...tenants.map(({ id, name, kind, hasLogin }) => ({ id, name, kind, managed: kind === 'person' && !hasLogin })),
        { id: ids.jannis, name: 'Jannis Winterfeld', kind: 'person', managed: false },
        { id: ids.oma, name: 'Greta Sommer', kind: 'person', managed: false },
      ],
    },
    documents, letters, tags, correspondents, categories, shares, handovers, channels, chats, deadlines,
    pdfPasswords: [{ id: newId(), tenantId: ids.mara, label: 'Bank, Kontoauszüge', sender: '', createdAt: at(3000) }],
    stacks: {
      open: [{
        id: newId(), tenantId: ids.mara, missing: [4], verdict: 'yes', mixed: false,
        documents: documents.filter((d) => d.tenantId === ids.mara && d.status === 'filed' && d.access.owner).slice(0, 3).map(({ id, title, pageCount, mime }) => ({ id, title, pageCount, mime })),
      }],
      joined: [],
    },
    duplicates: [{
      id: newId(), tenantId: costs.tenantId, mixed: false,
      documents: [paper(costs, true, []), paper(again, false, ['Eingegangen'])],
    }, {
      id: newId(), tenantId: kfz.tenantId, mixed: true, documents: [paper(kfz, true, []), paper(dup, false, [])],
    }],
    tips: [
      { key: 'deadlines_week', params: { count: 3 }, href: '/deadlines' },
      { key: 'missing_attachment', params: { count: 1 }, href: '/inbox' },
      { key: 'channel_login', params: { name: 'Postfach' }, href: `/settings/channels/${channelOf('imap')?.id}` },
      { key: 'share_suggested', params: { title: 'Stromrechnung November', name: 'Eltern' }, href: '/inbox' },
    ],
    jobs: [
      { id: newId(), kind: 'process', documentId: documents.find((d) => d.processing?.step === 'ocr')?.id ?? null, state: 'running', attempts: 1, updatedAt: at(0.01) },
      { id: newId(), kind: 'classify', documentId: documents.find((d) => d.processing?.step === 'classify')?.id ?? null, state: 'queued', attempts: 0, updatedAt: at(0.02) },
      { id: newId(), kind: 'process', documentId: documents.find((d) => d.processing?.error)?.id ?? null, state: 'dead', attempts: 1, error: 'pdf_encrypted', updatedAt: at(28) },
      { id: newId(), kind: 'webhook', documentId: null, state: 'dead', attempts: 8, error: 'connection refused', updatedAt: at(60) },
    ],
    pushEndpoints: [],
    webhooks: [{ id: newId(), tenantId: ids.studio, url: 'https://hooks.example.org/aktenfuchs', enabled: true, lastStatus: 200, lastAt: at(480), createdBy: { id: ids.userMara, name: 'Mara Winterfeld' } }],
    firefly: new Map([[ids.mara, { enabled: true, baseUrl: 'https://firefly.example.org', hasToken: true, createdBy: { id: ids.userMara, name: 'Mara Winterfeld' } }]]),
    fireflySuggestions: ([
      ['Stromrechnung November', 'Stadtwerke Abschlag Dezember', 'Stadtwerke Falkenbrück', 0, -3, 0.74],
      ['Stromrechnung November', 'Lastschrift Stadtwerke', 'Stadtwerke Falkenbrück Netz', 1.5, -8, 0.58],
      ['Rechnung Spülmaschine Lindal 60', 'Kartenzahlung Habermann', 'Elektro Habermann', 0, -4, 0.71],
    ] as const).flatMap(([title, booking, counterparty, more, day, confidence], i): T.FireflySuggestion[] => {
      const d = documents.find((x) => x.title === title)
      const amount = Number(d?.facts.find((f) => f.key === 'gross')?.value ?? 0) + more
      return d ? [{ id: newId(), documentId: d.id, documentTitle: d.title, transactionId: String(4102 + i), title: booking, counterparty, amount: amount.toFixed(2), currency: 'EUR', date: isoDay(day), confidence, url: `https://firefly.example.org/transactions/show/${4102 + i}` }] : []
    }),
    exports: [
      { id: newId(), tenantId: ids.mara, format: 'iso', state: 'done', volumes: [{ n: 1, filename: 'mara-winterfeld-1.iso', size: 4_690_000_000, fromYear: 2016, toYear: 2024 }, { n: 2, filename: 'mara-winterfeld-2.iso', size: 1_120_000_000, fromYear: 2024, toYear: 2026 }], createdAt: at(1500), finishedAt: at(1499) },
      { id: newId(), tenantId: ids.studio, format: 'zip', state: 'running', volumes: [], createdAt: at(0.1), finishedAt: null },
    ],
    ai: {
      enabled: true, newUsersAllowed: false, ownAllowed: true, userCap: 5, totalCap: 20, totalCapChosen: false, eurPerUsd: 0.9, month: isoDay(0).slice(0, 8) + '01', resumes: isoDay(0), unpriced: [],
      items: [
        { userId: ids.userMara, name: mara.name, disabled: false, allowed: true, lapsed: false, managed: false, capMode: 'default', ownCap: null, cap: 5, spent: { chat: 1.87, documents: 2.31, search: 0.004, total: 4.184 }, waiting: 0 },
        { userId: ids.userJannis, name: jannis.name, disabled: false, allowed: true, lapsed: false, managed: false, capMode: 'own', ownCap: 2.5, cap: 2.5, spent: { chat: 2.41, documents: 0.12, search: 0.001, total: 2.531 }, waiting: 3 },
        { userId: ids.userOma, name: greta.name, disabled: false, allowed: false, lapsed: false, managed: false, capMode: 'default', ownCap: null, cap: 5, spent: { chat: 0, documents: 0, search: 0, total: 0 }, waiting: 2 },
        { userId: null, name: '', disabled: false, allowed: true, lapsed: false, managed: false, capMode: 'default', ownCap: null, cap: null, spent: { chat: 0, documents: 0.06, search: 0, total: 0.06 }, waiting: 0 },
      ],
    },
    adminUsers: [
      { id: ids.userMara, name: mara.name, email: mara.email, isAdmin: true, disabled: false, hasOidc: true, hasLocal: true, tenantId: ids.mara, createdAt: at(9000), waitingSince: null, byGroup: false, aiAllowed: true, signInBy: null },
      { id: ids.userJannis, name: jannis.name, email: jannis.email, isAdmin: false, disabled: false, hasOidc: true, hasLocal: false, tenantId: ids.jannis, createdAt: at(8990), waitingSince: null, byGroup: false, aiAllowed: true, signInBy: null },
      { id: ids.userOma, name: greta.name, email: greta.email, isAdmin: false, disabled: false, hasOidc: false, hasLocal: true, tenantId: ids.oma, createdAt: at(400), waitingSince: null, byGroup: false, aiAllowed: false, signInBy: null },
      { id: newId(), name: 'Tilda Brandt', email: 'tilda@example.org', isAdmin: false, disabled: true, hasOidc: true, hasLocal: false, tenantId: newId(), createdAt: at(3), waitingSince: at(3), byGroup: false, aiAllowed: false, signInBy: null },
      { id: newId(), name: 'Bruno Falk', email: 'bruno.falk@example.org', isAdmin: false, disabled: true, hasOidc: true, hasLocal: false, tenantId: newId(), createdAt: at(50), waitingSince: at(50), byGroup: false, aiAllowed: false, signInBy: null },
    ],
    connectedApps: [
      { id: newId(), name: 'Claude', host: 'claude.ai', tenants: null, connectedAt: at(2000), lastUsedAt: at(35) },
      { id: newId(), name: 'Claude Code', host: 'localhost', tenants: null, connectedAt: at(9000), lastUsedAt: null },
    ],
    apiTokens: [{ id: newId(), name: 'Assistent am Schreibtisch', createdAt: at(700), expiresAt: null, lastUsedAt: at(12), off: false }],
    calendar: { url: 'https://akten.example.org/calendar/demo-token.ics', off: false },
    restoredTo: null,
    backup: seedBackup(),
  }
}

function seedBackup(): BackupDb {
  const id = newId()
  const days = [9, 33, 57, 81, 105, 129, 153, 700, 1400]
  const snapshots = days.map((hours) => snapshot(at(hours), hours === 1400))
  return {
    status: {
      keys: [
        { id: '5f0c1b7a90d2e463', name: 'Tresor', createdAt: at(2100), confirmedAt: at(2099) },
        { id: 'a81e44c07b39f25d', name: 'Bei den Eltern', createdAt: at(2100), confirmedAt: at(2098) },
      ],
      expected: true,
      targets: [{ ...backupTarget(id, 'winterfeld-backup', {}, 30, at(2100)), settled: true, lastOkAt: at(9), checkedAt: at(9), provedAt: at(400), shortestLock: at(-24 * 71), snapshots: snapshots.length, bytes: 6_410_000_000 }],
      restored: null,
    },
    ended: false,
    texts: new Map(),
    snapshots: new Map([[id, snapshots]]),
  }
}

function monthName(monthsAgo: number): string {
  const d = new Date()
  d.setDate(1)
  d.setMonth(d.getMonth() - monthsAgo)
  return d.toLocaleDateString('de-DE', { month: 'long', year: 'numeric' })
}

const paper = (d: T.DocumentDetail, digital: boolean, only: string[]): T.DuplicatePaper => ({
  id: d.id, title: d.title, pageCount: d.pageCount, mime: d.mime, status: d.status, date: d.docDate, correspondent: d.correspondent?.name ?? '',
  amount: d.facts.find((f) => f.key === 'gross')?.value ?? '', currency: 'EUR', number: '', source: d.source.kind, addedAt: d.addedAt, hasEInvoice: d.hasEInvoice, digital, only,
})
