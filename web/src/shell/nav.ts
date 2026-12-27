import { ArchiveIcon, CalendarClockIcon, ChartNoAxesColumnIcon, InboxIcon, MessageCircleIcon, SettingsIcon } from 'lucide-react'

/** Order of the sidebar; `key` is also the letter-independent name in `shell:nav`. */
export const NAV = [
  { key: 'inbox', to: '/inbox', icon: InboxIcon, hotkey: 'g i' },
  { key: 'archive', to: '/archive', icon: ArchiveIcon, hotkey: 'g a' },
  { key: 'chat', to: '/chat', icon: MessageCircleIcon, hotkey: 'g c' },
  { key: 'deadlines', to: '/deadlines', icon: CalendarClockIcon, hotkey: 'g d' },
  { key: 'stats', to: '/stats', icon: ChartNoAxesColumnIcon, hotkey: 'g s' },
] as const

export const SETTINGS = { key: 'settings', to: '/settings', icon: SettingsIcon, hotkey: 'g e' } as const
