import { useQuery } from '@tanstack/react-query'
import { EyeIcon, EyeOffIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type Channel } from '@/api'
import { useMe } from '@/app/session'
import { Button, Field, IconButton, Input, MultiCombobox, Switch, Textarea } from '@/ui'
import { Choices } from '../parts'
import { FIELDS, MIN_PASSWORD, type ConfigKey, type Draft, type DraftError, type FieldSpec, type SetupKind } from './config'

/** The fields a way in needs, with an explanation in the words of the device or mailbox. */
export function ConfigFields({ kind, draft, errors, onChange, hasPassword, domain, omit = [], fold = [], beside, instead, extra }: { kind: SetupKind; draft: Draft; errors: Partial<Record<string, DraftError>>; onChange: (draft: Draft) => void; hasPassword?: boolean; domain?: string; omit?: readonly ConfigKey[]; fold?: readonly ConfigKey[]; beside?: Partial<Record<ConfigKey, ReactNode>>; instead?: Partial<Record<ConfigKey, ReactNode>>; extra?: ReactNode }) {
  const { t, i18n } = useTranslation('settings')
  const { user } = useMe()
  const field = (f: FieldSpec): ReactNode => {
    if (f.type === 'switch')
      return user.isAdmin ? (
        <Switch key={f.key} label={t('config.allowLocal')} hint={t('config.allowLocalHint')} checked={Boolean(draft[f.key])} onCheckedChange={(on) => onChange({ ...draft, [f.key]: on ? 'true' : '' })} />
      ) : (
        <p key={f.key} className="text-sm text-ink-2">{t(draft[f.key] ? 'config.localAllowed' : 'config.localAsk')}</p>
      )
    const base = `config.${kind}.${f.key}`
    const hint = hasPassword && f.type === 'password' ? t('config.keepPassword') : i18n.exists(`settings:${base}Hint`) ? t(`${base}Hint`, { count: MIN_PASSWORD }) : undefined
    const props = {
      value: draft[f.key] ?? '',
      onChange: (e: { target: { value: string } }) => onChange({ ...draft, [f.key]: e.target.value }),
      placeholder: f.key === 'address' && domain ? t('config.addressExample', { domain }) : i18n.exists(`settings:${base}Example`) ? t(`${base}Example`) : undefined,
      autoCapitalize: 'none',
      autoCorrect: 'off',
      spellCheck: false,
    }
    const error = errors[f.key]
    return (
      <Field key={f.key} label={f.required || f.initial ? t(base) : t('optional', { label: t(base) })} hint={hint} error={error && t(`config.error.${error}`, { count: MIN_PASSWORD })}>
        {f.type === 'lines' ? (
          <Textarea rows={2} {...props} className="min-h-16!" />
        ) : f.type === 'password' ? (
          <PasswordInput {...props} />
        ) : (
          <Input {...props} type={f.type === 'number' ? 'text' : f.type} inputMode={f.type === 'number' ? 'numeric' : undefined} autoComplete="off" className={f.type === 'number' ? 'max-w-28' : undefined} />
        )}
      </Field>
    )
  }
  const withHelp = (f: FieldSpec) => (instead?.[f.key] ? <div key={f.key}>{instead[f.key]}</div> : beside?.[f.key] ? <div key={f.key} className="flex flex-col items-start gap-2 [&>:first-child]:self-stretch">{field(f)}{beside[f.key]}</div> : field(f))
  const fields = FIELDS[kind].filter((f) => !omit.includes(f.key))
  const folded = (f: FieldSpec) => f.more || fold.includes(f.key)
  const more = fields.filter(folded)
  const [open, setOpen] = useState(false)
  // A mistake in there must not stay hidden.
  const shown = open || more.some((f) => errors[f.key])
  return (
    <div className="flex flex-col gap-5">
      {fields.filter((f) => !folded(f)).map(withHelp)}
      {more.length > 0 && <Button variant="quiet" size="sm" aria-expanded={shown} className="-ml-3 self-start" onClick={() => setOpen(!shown)}>{t(shown ? 'config.less' : 'config.more')}</Button>}
      {shown && extra}
      {shown && more.map(withHelp)}
    </div>
  )
}

/** Has to be typed into devices as well, so it can be shown. */
export function PasswordInput(props: { id?: string; value: string; onChange: (e: { target: { value: string } }) => void; placeholder?: string }) {
  const { t } = useTranslation('settings')
  const [shown, setShown] = useState(false)
  return (
    <span className="relative block">
      <Input {...props} type={shown ? 'text' : 'password'} autoComplete="new-password" spellCheck={false} className="pr-12" />
      <IconButton label={t(shown ? 'hidePassword' : 'showPassword')} onClick={() => setShown(!shown)} className="absolute top-0 right-0">{shown ? <EyeOffIcon /> : <EyeIcon />}</IconButton>
    </span>
  )
}

export type Rules = Pick<Channel, 'aiPolicy' | 'defaultTagIds' | 'autoFile'>

/** What happens to documents that come in this way. */
export function RuleFields({ tenantId, value, chosen, onChange }: { tenantId: string; value: Rules; /** Only mails that fit come in. */ chosen?: boolean; onChange: (change: Partial<Rules>) => void }) {
  const { t } = useTranslation('settings')
  const tags = useQuery(queries.tags(tenantId))
  const ai = value.aiPolicy === 'standard'
  return (
    <div className="flex flex-col gap-6">
      <Switch label={t('ai.read')} hint={t(ai ? 'ai.on' : 'ai.off')} checked={ai} onCheckedChange={(on) => onChange({ aiPolicy: on ? 'standard' : 'none' })} />
      <Choices
        label={t('autoFile.label')}
        value={value.autoFile}
        onChange={(autoFile) => onChange({ autoFile })}
        options={(['off', 'confident', 'always'] as const).map((v) => ({ value: v, title: t(`autoFile.${v}`), hint: t(!ai && v === 'confident' ? 'autoFile.confidentNoAi' : chosen && v === 'always' ? 'autoFile.alwaysChosen' : `autoFile.${v}Hint`) }))}
      />
      <Field label={t('rules.tags')} hint={t('rules.tagsHint')}>
        <MultiCombobox
          value={value.defaultTagIds}
          onChange={(defaultTagIds) => onChange({ defaultTagIds })}
          loading={tags.isPending}
          options={(tags.data?.items ?? []).map((x) => ({ value: x.id, label: x.name, color: x.color }))}
          placeholder={t('rules.tagsNone')}
        />
      </Field>
    </div>
  )
}
