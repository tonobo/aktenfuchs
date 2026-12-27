import { ApiError, type Channel, type ChannelProblem, type MailAuth, type MailProvider } from '@/api'

/**
 * What the pages know about mail providers, from the help pages named in docs/mailboxes.md. The names are plain text on purpose:
 * the providers have rules for the use of their logos.
 */
type Provider = {
  name: string
  domains?: string
  auth?: MailAuth
  /** Number of steps in the texts `mailbox.guide.<provider>`. */
  steps: number
  /** Where the password for mail programs is made. */
  make?: string
  help?: string
  /** What the password is called there. */
  password: 'app' | 'mail' | 'plain'
}

export const PROVIDERS: Record<MailProvider, Provider> = {
  gmail: { name: 'Gmail', domains: 'gmail.com, googlemail.com', auth: 'google', steps: 3, make: 'https://myaccount.google.com/apppasswords', help: 'https://support.google.com/accounts/answer/185833', password: 'app' },
  outlook: { name: 'Outlook', domains: 'Hotmail, Live, Microsoft 365', auth: 'microsoft', steps: 0, help: 'https://support.microsoft.com/en-us/office/pop-imap-and-smtp-settings-for-outlook-com-d088b986-291d-42b8-9564-9c414e2aa040', password: 'plain' },
  icloud: { name: 'iCloud', domains: 'icloud.com, me.com, mac.com', steps: 3, make: 'https://account.apple.com', help: 'https://support.apple.com/102654', password: 'app' },
  gmx: { name: 'GMX', domains: 'gmx.de, gmx.net, gmx.at, gmx.ch', steps: 3, make: 'https://hilfe.gmx.net/account/logindaten/app-passwort.html', help: 'https://hilfe.gmx.net/pop-imap/einschalten.html', password: 'app' },
  webde: { name: 'WEB.DE', domains: 'web.de', steps: 3, make: 'https://hilfe.web.de/account/logindaten/app-passwort.html', help: 'https://hilfe.web.de/pop-imap/einschalten.html', password: 'app' },
  tonline: { name: 'T-Online', domains: 't-online.de, magenta.de', steps: 2, help: 'https://www.telekom.de/hilfe/apps-dienste/e-mail/app-programm-passwort', password: 'mail' },
  yahoo: { name: 'Yahoo', domains: 'yahoo.com, yahoo.de', steps: 2, make: 'https://login.yahoo.com/account/security', help: 'https://help.yahoo.com/kb/SLN15241.html', password: 'app' },
  mailboxorg: { name: 'mailbox.org', domains: 'mailbox.org', steps: 2, help: 'https://kb.mailbox.org/en/private/security-and-privacy/e-mail-password/', password: 'plain' },
  posteo: { name: 'Posteo', domains: 'posteo.de, posteo.net', steps: 2, help: 'https://posteo.de/en/blog/how-to-use-app-passwords-with-posteo', password: 'plain' },
  fastmail: { name: 'Fastmail', domains: 'fastmail.com', steps: 2, make: 'https://app.fastmail.com/settings/security', help: 'https://www.fastmail.com/help/articles/360058752854', password: 'app' },
  other: { name: '', steps: 0, password: 'plain' },
}
export const PROVIDER_KEYS = Object.keys(PROVIDERS) as MailProvider[]
export const isProvider = (s: unknown): s is MailProvider => typeof s === 'string' && s in PROVIDERS
export const hostOf = (url: unknown) => (typeof url === 'string' ? url : '').trim().replace(/^https?:\/\//i, '').split('/')[0]
/** The provider and the sign-in of a channel; `signer` names where people sign in. */
export const mailboxOf = ({ config: { provider, auth, url } }: Pick<Channel, 'config'>) => ({ provider: isProvider(provider) ? provider : ('other' as const), auth: isAuth(auth) ? auth : undefined, signer: isAuth(auth) ? AUTH_NAME[auth] || hostOf(url) : undefined })
/** A mail server goes by its host. */
export const AUTH_NAME: Record<MailAuth, string> = { google: 'Google', microsoft: 'Microsoft', server: '' }
export const isAuth = (s: unknown): s is MailAuth => typeof s === 'string' && s in AUTH_NAME
export const providerOf = (auth: MailAuth): MailProvider => ({ google: 'gmail', microsoft: 'outlook', server: 'other' } as const)[auth]

export const REASONS = ['cancelled', 'late', 'scope', 'mailbox', 'operator', 'policy', 'failed'] as const
export const reasonOf = (s?: string) => REASONS.find((r) => r === s) ?? 'failed'

const PROBLEMS: readonly ChannelProblem[] = ['login_expired', 'login_refused', 'mailbox_refused', 'operator', 'folder']
/** What a mail server had against a request, if there is advice for it. */
export const problemOf = (err: unknown) => (err instanceof ApiError ? PROBLEMS.find((p) => p === err.fields.problem) : undefined)

/** Folders people make for this. The first one found is suggested. */
export const OWN_FOLDERS = ['aktenfuchs', 'Belege', 'Receipts']
