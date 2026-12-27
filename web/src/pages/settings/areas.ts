import { ArchiveRestoreIcon, CableIcon, InboxIcon, KeyRoundIcon, ServerCogIcon, Share2Icon, SparklesIcon, TagsIcon, TriangleAlertIcon, UserRoundIcon, UsersRoundIcon, type LucideIcon } from 'lucide-react'

export type AreaKey = 'profile' | 'ai' | 'people' | 'sharing' | 'channels' | 'passwords' | 'vocabulary' | 'export' | 'integrations' | 'jobs' | 'admin'

export const AREA_ICONS: Record<AreaKey, LucideIcon> = {
  profile: UserRoundIcon,
  ai: SparklesIcon,
  people: UsersRoundIcon,
  sharing: Share2Icon,
  channels: InboxIcon,
  passwords: KeyRoundIcon,
  vocabulary: TagsIcon,
  export: ArchiveRestoreIcon,
  integrations: CableIcon,
  jobs: TriangleAlertIcon,
  admin: ServerCogIcon,
}

/** Grouped by what people come for, not by how it is stored. */
const GROUPS: { key: 'you' | 'together' | 'documents' | 'system'; areas: AreaKey[] }[] = [
  { key: 'you', areas: ['profile', 'ai'] },
  { key: 'together', areas: ['people', 'sharing'] },
  { key: 'documents', areas: ['channels', 'vocabulary', 'passwords'] },
  { key: 'system', areas: ['integrations', 'export', 'jobs', 'admin'] },
]

export const areaGroups = (isAdmin: boolean) => GROUPS.map((g) => ({ ...g, areas: g.areas.filter((a) => a !== 'admin' || isAdmin) }))
export const isArea = (s: string | undefined, isAdmin: boolean): s is AreaKey => s !== undefined && areaGroups(isAdmin).some((g) => (g.areas as string[]).includes(s))
