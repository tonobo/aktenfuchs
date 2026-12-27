import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type MyAi } from '@/api'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Fox } from '@/mascot'
import { Button } from '@/ui'

const CODES = ['ai_not_allowed', 'ai_cap', 'ai_cap_total', 'ai_own_cap', 'ai_own_off', 'ai_own_stopped', 'ai_own_failed'] as const
export type PauseCode = (typeof CODES)[number]
export const isPause = (code: string | null | undefined): code is PauseCode => CODES.some((c) => c === code)

/** With an AI of one's own, only that one counts. */
const refusalOf = (ai: MyAi) => (ai.own ? ai.own.refusal : ai.tenants.some((x) => x.person && x.goes === 'stopped') ? 'own_stopped' : ai.refusal)

/** Whether the fox may answer now. If nobody can tell, he may: the server has the last word. */
export function usePause(): { code: PauseCode | null; loading: boolean } {
  const { features } = useMe()
  const { data, isPending } = useQuery({ ...queries.ai(), enabled: features.ai })
  return { code: data?.enabled && refusalOf(data) ? `ai_${refusalOf(data)!}` : null, loading: features.ai && isPending }
}

/** Nothing is broken: he says until when he rests and who can change that. */
export function Paused({ code, action }: { code: PauseCode; action?: ReactNode }) {
  const { t } = useTranslation('chat')
  const { user } = useMe()
  const fmt = useFormat()
  const { data } = useQuery(queries.ai())
  const own = code.startsWith('ai_own')
  const next = new Date()
  next.setMonth(next.getMonth() + 1, 1)
  const values = { date: fmt.date(data?.resumes ?? next.toISOString()), names: data?.admins.length ? fmt.list(data.admins) : t('paused.somebody') }
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-3 rounded-md bg-press px-4 py-3">
      {user.mascot !== 'off' && <Fox state="sleep" size={72} className="shrink-0" />}
      <div className="min-w-48 flex-1 text-sm">
        <p className="font-semibold">{t(`paused.${code}.title`)}</p>
        <p className="mt-0.5 text-ink-2">{t(`paused.${code}.${user.isAdmin && !own ? 'admin' : 'text'}`, values)}</p>
      </div>
      {own ? <Button size="sm" asChild><Link to="/settings/$section" params={{ section: 'ai' }}>{t('paused.openOwn')}</Link></Button> : user.isAdmin && <Button size="sm" asChild><Link to="/settings/$section" params={{ section: 'admin' }}>{t('paused.open')}</Link></Button>}
      {(own || !user.isAdmin) && action}
    </div>
  )
}
