import { CheckIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { AiPolicy } from '@/api'
import { useScope } from '@/app/scope'
import { useMe, useWritableTenants } from '@/app/session'
import { cn } from '@/lib/cn'
import { Switch } from '@/ui'
import { TenantLabel } from './index'

/**
 * `aiPolicy` is missing while the page only shows that the archive allows AI: a file may wait
 * for long, and the server applies the rule that holds when it arrives.
 */
export type UploadChoice = { tenantId: string; aiPolicy?: AiPolicy }

/** Owner and AI rule for new files. Starts with the owner chosen in the sidebar, else with the user. */
export function useUploadChoice() {
  const { user } = useMe()
  const scope = useScope()
  const tenants = useWritableTenants()
  const [chosen, setTenant] = useState<string | null>(null)
  const [noAi, setNoAi] = useState<boolean | null>(null)
  const tenant = tenants.find((x) => x.id === chosen) ?? tenants.find((x) => x.id === scope) ?? tenants.find((x) => x.id === user.personalTenantId) ?? tenants[0]
  const none = noAi ?? tenant?.aiPolicyDefault === 'none'
  return {
    value: { tenantId: tenant?.id ?? user.personalTenantId, aiPolicy: none ? 'none' : noAi === false ? 'standard' : undefined } satisfies UploadChoice,
    tenants,
    setTenant: (id: string) => {
      setTenant(id)
      // "No AI" stays on whatever the new owner's default is. Allowing AI was meant for the old owner only.
      if (noAi === false) setNoAi(null)
    },
    setNoAi,
  }
}

export function UploadOptions({ choice, count = 1, className }: { choice: ReturnType<typeof useUploadChoice>; count?: number; className?: string }) {
  const { t } = useTranslation('upload')
  const { features } = useMe()
  const { value, tenants, setTenant, setNoAi } = choice
  return (
    <div className={cn('flex flex-col gap-4', className)}>
      {tenants.length > 1 && (
        <fieldset>
          <legend className="mb-2 text-sm font-semibold">{t('owner', { count })}</legend>
          <div className="flex flex-wrap gap-2">
            {tenants.map((x) => {
              const on = x.id === value.tenantId
              return (
                <label key={x.id} className={cn('inline-flex h-11 max-w-full cursor-pointer items-center gap-2 rounded-full border px-4 text-sm font-medium transition-colors duration-150 has-focus-visible:outline-2 has-focus-visible:outline-fox md:h-10', on ? 'border-fox bg-fox-soft' : 'border-line bg-card hover:border-line-strong')}>
                  <input type="radio" name="upload-owner" className="sr-only" checked={on} onChange={() => setTenant(x.id)} />
                  <TenantLabel tenant={x} />
                  {on && <CheckIcon aria-hidden className="size-4 shrink-0 text-fox-text" strokeWidth={2.5} />}
                </label>
              )
            })}
          </div>
        </fieldset>
      )}
      <Switch checked={value.aiPolicy === 'none'} onCheckedChange={setNoAi} label={t('noAi')} hint={t(value.aiPolicy === 'none' ? 'noAiOn' : features.ai ? 'noAiOff' : 'noAiUnused')} />
    </div>
  )
}
