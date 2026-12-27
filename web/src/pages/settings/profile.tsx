import { useMutation } from '@tanstack/react-query'
import { BellIcon, LaptopIcon, MoonIcon, SunIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMe, useUpdateMe } from '@/app/session'
import { useUnsaved } from '@/app/unsaved'
import { Fox } from '@/mascot'
import { Button, Field, Input, Section, Segmented, Switch, toastError } from '@/ui'
import { Area, Choices } from './parts'
import { usePush } from './push'

export function ProfileArea() {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const update = useUpdateMe()
  return (
    <Area title={t('area.profile.title')} description={t('area.profile.text')}>
      <NameForm key={user.name} />
      <Section title={t('profile.look')}>
        <div className="flex flex-col gap-1.5">
          <span className="text-sm font-semibold">{t('profile.language')}</span>
          <Segmented className="self-start" label={t('profile.language')} value={user.locale} onChange={(locale) => update.mutate({ locale })} options={[{ value: 'de', label: 'Deutsch' }, { value: 'en', label: 'English' }]} />
        </div>
        <div className="flex flex-col gap-1.5">
          <span className="text-sm font-semibold">{t('profile.theme')}</span>
          <Segmented
            className="w-full max-w-sm [&_svg]:shrink-0"
            label={t('profile.theme')}
            value={user.theme}
            onChange={(theme) => update.mutate({ theme })}
            options={[
              { value: 'system', label: <><LaptopIcon aria-hidden />{t('profile.system')}</> },
              { value: 'light', label: <><SunIcon aria-hidden />{t('profile.light')}</> },
              { value: 'dark', label: <><MoonIcon aria-hidden />{t('profile.dark')}</> },
            ]}
          />
        </div>
      </Section>
      <Section title={t('fox.title')} description={t('fox.text')}>
        <div className="flex items-end gap-6">
          <div className="min-w-0 flex-1">
            <Choices
              hideLabel
              label={t('fox.title')}
              value={user.mascot}
              onChange={(mascot) => update.mutate({ mascot })}
              options={(['full', 'quiet', 'off'] as const).map((value) => ({ value, title: t(`fox.${value}`), hint: t(`fox.${value}Hint`) }))}
            />
          </div>
          <div className="hidden w-32 justify-center sm:flex">{user.mascot !== 'off' && <Fox state={user.mascot === 'full' ? 'tip' : 'idle'} size={128} />}</div>
        </div>
      </Section>
      <PushSection />
    </Area>
  )
}

function NameForm() {
  const { t } = useTranslation('settings')
  const { user } = useMe()
  const update = useUpdateMe()
  const [name, setName] = useState(user.name)
  const changed = name.trim() !== '' && name.trim() !== user.name
  useUnsaved(changed)
  return (
    <form
      className="flex max-w-sm flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault()
        if (changed) update.mutate({ name: name.trim() })
      }}
    >
      <Field label={t('profile.name')} hint={t('profile.email', { email: user.email })}>
        <Input value={name} autoComplete="name" maxLength={100} onChange={(e) => setName(e.target.value)} />
      </Field>
      {changed && <Button type="submit" variant="primary" busy={update.isPending} className="self-start">{t('save')}</Button>}
    </form>
  )
}

function PushSection() {
  const { t } = useTranslation('settings')
  const { state, turn } = usePush()
  const change = useMutation({ mutationFn: turn, onError: toastError })
  const usable = state === 'on' || state === 'off'
  return (
    <Section title={t('push.title')} description={t('push.text')}>
      {usable ? (
        <Switch label={t('push.switch')} hint={t('push.hint')} checked={state === 'on'} disabled={change.isPending} onCheckedChange={(on) => change.mutate(on)} />
      ) : (
        state !== 'loading' && <p className="flex items-start gap-2.5 text-sm text-ink-2"><BellIcon aria-hidden className="mt-0.5 size-4 shrink-0" />{t(`push.${state}`)}</p>
      )}
    </Section>
  )
}
