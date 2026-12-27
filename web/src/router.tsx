import { createRootRoute, createRoute, createRouter, lazyRouteComponent, Outlet, redirect } from '@tanstack/react-router'
import { ApiError, keys, type DocStatus, type DocumentFilter, type Me } from '@/api'
import { handleScope, syncScope } from '@/app/scope'
import { handleSignedOut, loadMe, queryClient } from '@/app/session'
import { SOURCES } from '@/pages/archive/filters/model'
import { AppLayout } from '@/shell/layout'
import { ErrorScreen, NotFoundScreen } from '@/shell/screens'

/**
 * Every route of the app. Pages live in `src/pages/<name>/index.tsx` and export
 * one component; they are loaded when they are opened first.
 */

// ----- search params: unknown or malformed values are dropped, never an error -----

type Raw = Record<string, unknown>
const str = (v: unknown) => (typeof v === 'string' && v !== '' ? v : typeof v === 'number' ? String(v) : undefined)
const oneOf = <T extends string>(v: unknown, all: readonly T[]) => all.find((x) => x === v)
const strings = (v: unknown) => {
  const list = [v].flat().flatMap((x) => str(x) ?? [])
  return list.length ? list : undefined
}
const int = (v: unknown) => (Number.isInteger(Number(v)) && Number(v) > 0 ? Number(v) : undefined)
/** Drops undefined values, so that links stay short. */
const compact = <T extends object>(o: T) => Object.fromEntries(Object.entries(o).filter(([, v]) => v !== undefined)) as T

const STATUS: readonly DocStatus[] = ['processing', 'inbox', 'filed', 'trashed']

/** Pages about the documents of one owner carry the choice as `tenant`. They read it with `useScope()`. */
export type ScopeSearch = { tenant?: string }
const scopeSearch = (s: Raw): ScopeSearch => compact({ tenant: str(s.tenant) })
/** Takes the owner of the address over, or writes the choice into an address without one. */
const followScope = ({ search, preload, location }: { search: ScopeSearch; preload: boolean; location: { pathname: string } }) => {
  if (preload) return
  const me = queryClient.getQueryData<Me>(keys.me())
  const change = syncScope(search.tenant, me?.tenants.filter((t) => t.kind !== 'virtual').map((t) => t.id) ?? [])
  if (change) throw redirect({ to: location.pathname, search: compact({ ...search, tenant: change.tenant }) as never, replace: true })
}

/** The document filters of `docs/api.md`, except the owner: that comes from `useScope()`. */
export type FilterSearch = Omit<DocumentFilter, 'tenant'>
const filterSearch = (s: Raw): FilterSearch =>
  compact({
    status: oneOf(s.status, STATUS),
    tag: strings(s.tag),
    correspondent: str(s.correspondent),
    category: str(s.category),
    from: str(s.from),
    to: str(s.to),
    amountMin: str(s.amountMin),
    amountMax: str(s.amountMax),
    mime: str(s.mime),
    shared: oneOf(s.shared, ['with_me', 'by_me']),
    ai: oneOf(s.ai, ['none']),
    source: oneOf(s.source, SOURCES),
    own: s.own === 1 || s.own === '1' ? 1 : undefined,
    sort: oneOf(s.sort, ['added', 'date', 'title', 'amount']),
    dir: oneOf(s.dir, ['asc', 'desc']),
  })

export type ArchiveSearch = FilterSearch & ScopeSearch & { view?: 'list' | 'grid' }
/** `noPeriod` holds the words of `q` that are not meant as a period. */
export type SearchSearch = FilterSearch & ScopeSearch & { q?: string; noPeriod?: string }
/** `error` comes from the sign-in service, through the server. */
export type LoginSearch = { next?: string; error?: string }
export type WaitingSearch = { next?: string }
/** `page` and `q` open the viewer at a hit; `tab` names a side panel. */
export type DocumentSearch = { page?: number; q?: string; tab?: string }
/** `incoming` is a batch from `stashIncoming`, or `failed`. */
export type UploadSearch = { incoming?: string }
/** `q` is sent as the first question of a new chat; `documentId` limits it to one document. */
/** Setting up a way in. The server adds `login` or, if it failed, `signin` with a reason after a sign-in at `auth`. */
export type SettingsSearch = { way?: string; provider?: string; login?: string; signin?: string; auth?: string; view?: string }
export type ChatSearch = { q?: string; documentId?: string }
/** Without `view` the spending. */
export type StatsSearch = ScopeSearch & { view?: 'filing' | 'fips'; from?: string; to?: string; own?: true }

// ----- routes -----

const root = createRootRoute({ component: Outlet, notFoundComponent: NotFoundScreen, errorComponent: ErrorScreen })

const login = createRoute({
  getParentRoute: () => root,
  path: '/login',
  validateSearch: (s: Raw): LoginSearch => compact({ next: str(s.next), error: str(s.error) }),
  component: lazyRouteComponent(() => import('@/shell/login'), 'LoginScreen'),
})

const waiting = createRoute({
  getParentRoute: () => root,
  path: '/waiting',
  validateSearch: (s: Raw): WaitingSearch => compact({ next: str(s.next) }),
  component: lazyRouteComponent(() => import('@/shell/waiting'), 'WaitingScreen'),
})

const devFox = createRoute({
  getParentRoute: () => root,
  path: '/dev/fox',
  component: lazyRouteComponent(() => import('@/mascot/DevFox'), 'DevFox'),
})

/** Gallery of `src/ui`, not part of production builds. */
const devUi = createRoute({
  getParentRoute: () => root,
  path: '/dev/ui',
  component: import.meta.env.DEV ? lazyRouteComponent(() => import('@/shell/dev-ui'), 'DevUi') : NotFoundScreen,
})

const app = createRoute({
  getParentRoute: () => root,
  id: 'app',
  beforeLoad: async ({ location }) => {
    try {
      await loadMe()
    } catch (err) {
      const search = location.href === '/' ? {} : { next: location.href }
      if (err instanceof ApiError && err.code === 'unauthorized') throw redirect({ to: '/login', search, replace: true })
      if (err instanceof ApiError && err.code === 'approval_pending') throw redirect({ to: '/waiting', search, replace: true })
      throw err
    }
  },
  component: AppLayout,
  errorComponent: ErrorScreen,
})

const home = createRoute({
  getParentRoute: () => app,
  path: '/',
  beforeLoad: () => {
    throw redirect({ to: '/inbox', replace: true })
  },
})
const inbox = createRoute({ getParentRoute: () => app, path: '/inbox', validateSearch: scopeSearch, beforeLoad: followScope, component: lazyRouteComponent(() => import('@/pages/inbox'), 'InboxPage') })
const document_ = createRoute({
  getParentRoute: () => app,
  path: '/documents/$documentId',
  validateSearch: (s: Raw): DocumentSearch => compact({ page: int(s.page), q: str(s.q), tab: str(s.tab) }),
  component: lazyRouteComponent(() => import('@/pages/document'), 'DocumentPage'),
})
const upload = createRoute({
  getParentRoute: () => app,
  path: '/upload',
  validateSearch: (s: Raw): UploadSearch => compact({ incoming: str(s.incoming) }),
  component: lazyRouteComponent(() => import('@/pages/upload'), 'UploadPage'),
})
const camera = createRoute({
  getParentRoute: () => app,
  path: '/camera',
  // The camera needs the whole screen, so the shell steps back.
  staticData: { bare: true },
  component: lazyRouteComponent(() => import('@/pages/camera'), 'CameraPage'),
})
/** Where apps come from that want access. The server makes `request`; it must reach it unchanged. */
const connect = createRoute({
  getParentRoute: () => app,
  path: '/mcp/connect',
  staticData: { bare: true },
  validateSearch: (s: Raw): { request?: string } => compact({ request: str(s.request) }),
  component: lazyRouteComponent(() => import('@/pages/connect'), 'ConnectPage'),
})
const archive = createRoute({
  getParentRoute: () => app,
  path: '/archive',
  validateSearch: (s: Raw): ArchiveSearch => compact({ ...scopeSearch(s), ...filterSearch(s), view: oneOf(s.view, ['list', 'grid']) }),
  beforeLoad: followScope,
  component: lazyRouteComponent(() => import('@/pages/archive'), 'ArchivePage'),
})
const search = createRoute({
  getParentRoute: () => app,
  path: '/search',
  validateSearch: (s: Raw): SearchSearch => compact({ ...scopeSearch(s), ...filterSearch(s), q: str(s.q), noPeriod: str(s.noPeriod) }),
  beforeLoad: followScope,
  component: lazyRouteComponent(() => import('@/pages/search'), 'SearchPage'),
})
const chatSearch = (s: Raw): ChatSearch => compact({ q: str(s.q), documentId: str(s.documentId) })
const chatPage = lazyRouteComponent(() => import('@/pages/chat'), 'ChatPage')
const chat = createRoute({ getParentRoute: () => app, path: '/chat', validateSearch: chatSearch, component: chatPage })
const chatOne = createRoute({ getParentRoute: () => app, path: '/chat/$chatId', validateSearch: chatSearch, component: chatPage })
const deadlines = createRoute({ getParentRoute: () => app, path: '/deadlines', validateSearch: scopeSearch, beforeLoad: followScope, component: lazyRouteComponent(() => import('@/pages/deadlines'), 'DeadlinesPage') })
const tidy = createRoute({ getParentRoute: () => app, path: '/tidy', validateSearch: scopeSearch, beforeLoad: followScope, component: lazyRouteComponent(() => import('@/pages/tidy'), 'TidyPage') })
const stats = createRoute({
  getParentRoute: () => app,
  path: '/stats',
  validateSearch: (s: Raw): StatsSearch => compact({ ...scopeSearch(s), view: oneOf(s.view, ['filing', 'fips']), from: str(s.from), to: str(s.to), own: s.own === true || s.own === 'true' ? (true as const) : undefined }),
  beforeLoad: followScope,
  component: lazyRouteComponent(() => import('@/pages/stats'), 'StatsPage'),
})
const settingsPage = lazyRouteComponent(() => import('@/pages/settings'), 'SettingsPage')
const settings = createRoute({ getParentRoute: () => app, path: '/settings', component: settingsPage })
/** `section` is up to the settings page, `itemId` is one tenant, channel and so on. */
const settingsSection = createRoute({ getParentRoute: () => app, path: '/settings/$section', component: settingsPage })
const settingsItem = createRoute({
  getParentRoute: () => app,
  path: '/settings/$section/$itemId',
  validateSearch: (s: Raw): SettingsSearch => compact({ way: str(s.way), provider: str(s.provider), login: str(s.login), signin: str(s.signin), auth: str(s.auth), view: str(s.view) }),
  component: settingsPage,
})

const routeTree = root.addChildren([
  login,
  waiting,
  devFox,
  devUi,
  app.addChildren([home, inbox, document_, upload, camera, connect, archive, search, chat, chatOne, deadlines, tidy, stats, settings, settingsSection, settingsItem]),
])

export const router = createRouter({
  routeTree,
  defaultPreload: 'intent',
  defaultErrorComponent: ErrorScreen,
  defaultNotFoundComponent: NotFoundScreen,
  scrollRestoration: true,
})

const SCOPED = ['/inbox', '/archive', '/search', '/deadlines', '/tidy', '/stats']
handleScope((tenant) => {
  const { pathname } = router.state.location
  if (SCOPED.includes(pathname)) void router.navigate({ to: pathname, search: ((s: object) => compact({ ...s, tenant: tenant ?? undefined })) as never, replace: true, resetScroll: false })
})

handleSignedOut((how) => {
  const { href, pathname } = router.state.location
  if (pathname === '/login') return location.reload()
  const next = encodeURIComponent(href)
  location.replace(how === 'other' ? '/' : how === 'expired' ? `/login?next=${next}` : how === 'waiting' ? `/waiting?next=${next}` : '/login')
})

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
  interface StaticDataRouteOption {
    /** Hides navigation, search and the fox. */
    bare?: boolean
  }
}
