import { ExternalLinkIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, type ChannelProblem, type MailAuth, type MailProvider, type MailServer } from '@/api'
import { leaveTo } from '@/lib/leave'
import { Button } from '@/ui'
import { useAct } from '../parts'
import { AUTH_NAME, PROVIDERS } from './providers'

export const OutLink = ({ href, children }: { href: string; children: ReactNode }) => (
  <a href={href} target="_blank" rel="noreferrer" className="touch inline-flex items-center gap-1.5 font-semibold text-fox-text underline underline-offset-3">
    {children}
    <ExternalLinkIcon aria-hidden className="size-4 shrink-0" />
  </a>
)

type SignIn = { address?: string; channelId?: string } & MailServer
/** Sends the browser to Google, Microsoft or the mail server. */
export function useSignIn(auth: MailAuth, onLeave?: () => void) {
  const { t } = useTranslation('settings')
  return useAct((body: SignIn) => api.mailboxes.signIn({ auth, ...body }), {
    refresh: [],
    conflict: auth === 'server' ? t('mailbox.noServerSignIn') : t('mailbox.notSetUp', { name: AUTH_NAME[auth] }),
    onDone: ({ url }) => { onLeave?.(); leaveTo(url) },
  })
}

/** Goes to Google, Microsoft or the mail server. A plain button: "Sign in with" and the logos have rules of their own. */
export function SignInButton({ auth, address, channelId, server, disabled, onLeave, children }: { auth: MailAuth; address?: string; channelId?: string; server?: MailServer; disabled?: () => boolean; onLeave?: () => void; children?: ReactNode }) {
  const { t } = useTranslation('settings')
  const go = useSignIn(auth, onLeave)
  return (
    <Button variant="primary" busy={go.isPending} onClick={() => { if (!disabled?.()) go.mutate({ address, channelId, ...server }) }}>
      {children ?? t('mailbox.goTo', { name: AUTH_NAME[auth] })}
    </Button>
  )
}

/** The steps to the password, in the words of the provider. */
export function ProviderGuide({ provider }: { provider: MailProvider }) {
  const { t } = useTranslation('settings')
  const p = PROVIDERS[provider]
  if (!p.steps) return null
  return (
    <div className="flex flex-col gap-4">
      <ol className="flex flex-col gap-3">
        {Array.from({ length: p.steps }, (_, i) => (
          <li key={i} className="flex gap-3 text-sm">
            <span aria-hidden className="num grid size-6 shrink-0 place-items-center rounded-full bg-ink text-xs font-bold text-sheet">{i + 1}</span>
            <span className="min-w-0 flex-1 pt-0.5">{t(`mailbox.guide.${provider}.${i + 1}`)}</span>
          </li>
        ))}
      </ol>
      <p className="flex flex-wrap gap-x-6 gap-y-2 text-sm">
        {p.make && <OutLink href={p.make}>{t('mailbox.make', { name: p.name })}</OutLink>}
        {p.help && <OutLink href={p.help}>{t('mailbox.help', { name: p.name })}</OutLink>}
      </p>
    </div>
  )
}

/** What to do now, instead of what the server said. */
export function useAdvice() {
  const { t, i18n } = useTranslation('settings')
  return (problem: ChannelProblem, provider: MailProvider = 'other', signer?: string) => {
    const own = `mailbox.advice.${problem}_${provider}`
    return t(i18n.exists(`settings:${own}`) ? own : `mailbox.advice.${problem}`, { name: signer ?? PROVIDERS[provider].name })
  }
}
