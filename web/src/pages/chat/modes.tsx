import { CheckIcon, ChevronDownIcon, EyeIcon, MessageCircleQuestionIcon, PencilIcon, ZapIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ChatMode } from '@/api'
import { cn } from '@/lib/cn'
import { Menu, MenuLabel, MenuRadio } from '@/ui'

const MODES = [
  ['read', EyeIcon],
  ['ask', MessageCircleQuestionIcon],
  ['edit', PencilIcon],
  ['auto', ZapIcon],
] as const satisfies readonly (readonly [ChatMode, unknown])[]

// Only the modes in which Fips changes things without asking stand out.
const looks: Record<ChatMode, string> = {
  read: 'text-ink-2 hover:bg-hover hover:text-ink',
  ask: 'text-ink-2 hover:bg-hover hover:text-ink',
  edit: 'bg-press text-ink',
  auto: 'bg-fox-soft text-fox-text',
}

/** What Fips may do in this chat. */
export function ModeChoice({ value, onChange }: { value: ChatMode; onChange: (mode: ChatMode) => void }) {
  const { t } = useTranslation('chat')
  const Icon = MODES.find(([mode]) => mode === value)?.[1] ?? EyeIcon
  return (
    <Menu
      align="start"
      side="top"
      trigger={
        <button type="button" className={cn('inline-flex min-h-11 shrink-0 items-center gap-1.5 rounded-md px-2.5 text-sm font-medium transition-colors duration-150 md:min-h-9', looks[value])}>
          <span className="sr-only">{t('mode.title')}: </span>
          <Icon aria-hidden className="size-4" />
          {t(`mode.${value}.name`)}
          <ChevronDownIcon aria-hidden className="size-4" />
        </button>
      }
    >
      <MenuLabel>{t('mode.title')}</MenuLabel>
      <MenuRadio
        value={value}
        onChange={onChange}
        options={MODES.map(([mode, ModeIcon]) => ({
          value: mode,
          icon: <ModeIcon aria-hidden />,
          label: (
            <span className="flex w-76 max-w-[calc(100vw-7rem)] items-center gap-2 py-2">
              <span className="flex-1">
                <span className="block font-semibold">{t(`mode.${mode}.name`)}</span>
                <span className="block font-normal text-ink-2">{t(`mode.${mode}.text`)}</span>
              </span>
              <CheckIcon aria-hidden className={cn(mode !== value && 'invisible')} />
            </span>
          ),
        }))}
      />
    </Menu>
  )
}
