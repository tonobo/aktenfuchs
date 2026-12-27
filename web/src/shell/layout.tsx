import { Link, Outlet, useMatches, useNavigate, useRouterState } from '@tanstack/react-router'
import {
  CheckIcon, ChevronsUpDownIcon, CloudOffIcon, KeyboardIcon, LaptopIcon, LogOutIcon, MenuIcon, MoonIcon, ScanLineIcon, SearchIcon, SunIcon, UploadIcon, UsersIcon,
} from 'lucide-react'
import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { loginUrl } from '@/api'
import { useLiveEvents } from '@/app/live'
import { setScope, useScope } from '@/app/scope'
import { update } from '@/app/pwa'
import { useMe, useUpdateMe } from '@/app/session'
import { UnsavedGuard } from '@/app/unsaved'
import { useSlowWrites } from '@/app/writes'
import { TenantLabel } from '@/components/document'
import { cn } from '@/lib/cn'
import { modKey, useHotkeys } from '@/lib/hotkeys'
import { isPast, useFormat } from '@/lib/format'
import { useIsWide, useOnline } from '@/lib/store'
import { retryUploads, useUploads } from '@/lib/upload'
import { Fox } from '@/mascot'
import { Banner, Button, Kbd, Menu, MenuItem, MenuLabel, MenuRadio, MenuSeparator, Segmented, Sheet, Spinner } from '@/ui'
import { DropZone } from './drop-zone'
import { BarFox, CornerFox } from './fox'
import { NAV, SETTINGS } from './nav'
import { BackupBanner, RestoredBanner } from './notices'
import { ShortcutsDialog } from './shortcuts'
import { SignInAgain } from './sign-in-again'
import { SignOutDialogs, useSignOut } from './sign-out'

const CommandPalette = lazy(() => import('@/components/palette').then((m) => ({ default: m.CommandPalette })))

export function AppLayout() {
  const { t } = useTranslation('shell')
  const navigate = useNavigate()
  const wide = useIsWide()
  const bare = useMatches({ select: (m) => m.some((x) => x.staticData.bare) })
  const [palette, setPalette] = useState(false)
  const [shortcuts, setShortcuts] = useState(false)
  useLiveEvents()
  useUploadRetries()
  useSlowWrites()
  const main = useFocusOnNavigation()
  useLayoutEffect(() => {
    // Without navigation there is another place for messages.
    document.documentElement.toggleAttribute('data-bare', bare)
  }, [bare])

  useHotkeys({
    '/': () => setPalette(true),
    'mod+k': () => setPalette(true),
    u: () => void navigate({ to: '/upload' }),
    '?': () => setShortcuts(true),
    ...Object.fromEntries([...NAV, SETTINGS].map((n) => [n.hotkey, () => void navigate({ to: n.to })])),
  }, !bare)

  const overlays = (
    <>
      <DropZone />
      <UnsavedGuard />
      <SignOutDialogs />
      <SignInAgain />
      <ShortcutsDialog open={shortcuts} onOpenChange={setShortcuts} />
      {palette && <Suspense><CommandPalette open onOpenChange={setPalette} /></Suspense>}
    </>
  )
  if (bare) return <main ref={main} tabIndex={-1} className="min-h-dvh outline-none"><Outlet />{overlays}</main>

  return (
    <div className="md:grid md:grid-cols-[4.75rem_minmax(0,1fr)] lg:grid-cols-[15.5rem_minmax(0,1fr)]">
      <a href="#main" className="sr-only z-[70] rounded-md bg-ink px-4 py-3 text-sm font-semibold text-sheet focus:not-sr-only focus:fixed focus:top-3 focus:left-3">{t('skip')}</a>
      {wide && <Sidebar onShortcuts={() => setShortcuts(true)} />}
      {/* The content sheet. The active tab of the sidebar runs into it. */}
      <div className="flex min-h-dvh min-w-0 flex-col bg-sheet md:mt-2 md:min-h-[calc(100dvh-0.5rem)] md:rounded-tl-lg">
        <TopBar wide={wide} onSearch={() => setPalette(true)} />
        <OfflineBanner />
        <UpdateBanner />
        <SignInBanner />
        <RestoredBanner />
        <BackupBanner />
        <main ref={main} id="main" tabIndex={-1} className="flex-1 pb-[var(--bar-h)] outline-none">
          <Outlet />
        </main>
      </div>
      {!wide && <BottomBar />}
      {overlays}
    </div>
  )
}

/** After a page change, screen readers and the keyboard continue at the new content. */
function useFocusOnNavigation() {
  const ref = useRef<HTMLElement>(null)
  const path = useRouterState({ select: (s) => s.resolvedLocation?.pathname })
  const last = useRef(path)
  useEffect(() => {
    if (last.current && last.current !== path && !ref.current?.contains(document.activeElement)) ref.current?.focus({ preventScroll: true })
    last.current = path
  }, [path])
  return ref
}

function useUploadRetries() {
  useEffect(() => {
    const retry = () => document.visibilityState === 'visible' && void retryUploads()
    window.addEventListener('online', retry)
    document.addEventListener('visibilitychange', retry)
    const timer = setInterval(retry, 60_000)
    return () => {
      window.removeEventListener('online', retry)
      document.removeEventListener('visibilitychange', retry)
      clearInterval(timer)
    }
  }, [])
}

// ----- desktop -----

function Sidebar({ onShortcuts }: { onShortcuts: () => void }) {
  const { t } = useTranslation('shell')
  return (
    <div className="sticky top-0 flex h-dvh flex-col overflow-y-auto pt-4 pb-3 [scrollbar-width:none]">
      <Link to="/inbox" className="mx-3 mb-4 flex items-center gap-2.5 rounded-md px-1.5 max-lg:justify-center">
        <Fox state="idle" variant="mark" size={34} />
        <span className="text-lg font-bold tracking-[-0.03em] max-lg:sr-only">aktenfuchs</span>
      </Link>
      <div className="mx-3 mb-3 max-lg:hidden"><ScopeMenu /></div>
      <nav aria-label={t('nav.main')} className="flex flex-col gap-1 pl-3">
        {NAV.map((n) => <SideLink key={n.key} item={n} />)}
        <div aria-hidden className="h-3" />
        <SideLink item={SETTINGS} />
      </nav>
      <div className="mt-auto px-3 pt-6 max-lg:hidden"><CornerFox /></div>
      <div className="mt-auto grid justify-center pt-6 lg:hidden"><BarFox className="hover:text-ink" /></div>
      <div className="mt-3 px-3"><AccountMenu onShortcuts={onShortcuts} /></div>
    </div>
  )
}

function SideLink({ item }: { item: (typeof NAV)[number] | typeof SETTINGS }) {
  const { t } = useTranslation('shell')
  const Icon = item.icon
  return (
    <Link
      to={item.to}
      title={t(`nav.${item.key}`)}
      className="group flex h-11 items-center gap-3 pr-4 pl-3 text-sm font-semibold max-lg:justify-center max-lg:pr-6"
      activeProps={{ className: 'folder-tab text-ink' }}
      inactiveProps={{ className: 'mr-3 rounded-md text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink max-lg:pr-3' }}
    >
      {({ isActive }) => (
        <>
          <span className="relative">
            <Icon aria-hidden className={cn('size-5', isActive && 'text-fox-text')} strokeWidth={isActive ? 2.4 : 2} />
            <CountDot of={item.key} className="absolute -top-1 -right-1.5 lg:hidden" />
          </span>
          <span className="flex-1 max-lg:sr-only">{t(`nav.${item.key}`)}</span>
          <Count of={item.key} className="max-lg:sr-only" />
        </>
      )}
    </Link>
  )
}

type NavKey = (typeof NAV)[number]['key'] | 'settings'

/** What waits behind a link: new documents, or people whom an admin has to let in. */
function useCount(key: NavKey) {
  const { inboxCount, waitingAccounts } = useMe()
  return key === 'inbox' ? inboxCount : key === 'settings' ? waitingAccounts : 0
}

function Count({ of, className }: { of: NavKey; className?: string }) {
  const { t } = useTranslation('shell')
  const count = useCount(of)
  if (!count) return null
  return (
    <span className={cn('num grid h-5.5 min-w-5.5 place-items-center rounded-full bg-fox px-1.5 text-xs font-bold text-on-fox', className)}>
      <span aria-hidden className="whitespace-nowrap">{count > 99 ? '99+' : count}</span>
      <span className="sr-only">{t(of === 'inbox' ? 'inboxCount' : 'waitingCount', { count })}</span>
    </span>
  )
}

function CountDot({ of, className }: { of: NavKey; className?: string }) {
  return useCount(of) ? <span aria-hidden className={cn('size-2.5 rounded-full bg-fox ring-2 ring-canvas', className)} /> : null
}

function useScopeOptions() {
  const { t } = useTranslation('shell')
  const owners = useMe().tenants.filter((x) => x.kind !== 'virtual')
  return [
    { value: 'all', label: t('scope.all'), icon: <UsersIcon /> },
    ...owners.map((o) => ({ value: o.id, label: <TenantLabel tenant={o} /> })),
  ]
}

function ScopeMenu() {
  const { t } = useTranslation('shell')
  const scope = useScope()
  const options = useScopeOptions()
  const current = options.find((o) => o.value === (scope ?? 'all'))
  return (
    <Menu
      align="start"
      trigger={
        <button type="button" className="flex h-10 w-full items-center gap-2 rounded-md border border-line-strong/40 px-3 text-left text-sm font-medium transition-colors duration-150 hover:border-line-strong">
          <span className="sr-only">{t('scope.label')}</span>
          <span className="min-w-0 flex-1 truncate">{current?.label}</span>
          <ChevronsUpDownIcon aria-hidden className="size-4 text-ink-2" />
        </button>
      }
    >
      <MenuLabel>{t('scope.label')}</MenuLabel>
      <MenuRadio value={scope ?? 'all'} onChange={(v) => setScope(v === 'all' ? null : v)} options={options} />
    </Menu>
  )
}

function Avatar({ className }: { className?: string }) {
  const { user } = useMe()
  const initials = user.name.split(/\s+/).map((w) => w[0]).slice(0, 2).join('').toUpperCase()
  return <span aria-hidden className={cn('grid size-8 shrink-0 place-items-center rounded-full bg-ink text-xs font-bold text-sheet', className)}>{initials}</span>
}

function useAppearance() {
  const { t } = useTranslation('shell')
  const { user } = useMe()
  const update = useUpdateMe()
  return {
    user,
    theme: {
      value: user.theme,
      onChange: (theme: typeof user.theme) => update.mutate({ theme }),
      options: [
        { value: 'system' as const, label: t('account.system'), icon: <LaptopIcon /> },
        { value: 'light' as const, label: t('account.light'), icon: <SunIcon /> },
        { value: 'dark' as const, label: t('account.dark'), icon: <MoonIcon /> },
      ],
    },
    language: {
      value: user.locale,
      onChange: (locale: typeof user.locale) => update.mutate({ locale }),
      // Each language in its own words, so people find theirs in any case.
      options: [{ value: 'de' as const, label: 'Deutsch' }, { value: 'en' as const, label: 'English' }],
    },
  }
}

function AccountMenu({ onShortcuts }: { onShortcuts: () => void }) {
  const { t } = useTranslation('shell')
  const { user, theme, language } = useAppearance()
  const { signOut } = useSignOut()
  return (
    <Menu
      align="start"
      side="top"
      trigger={
        <button type="button" className="flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left transition-colors duration-150 hover:bg-hover max-lg:justify-center max-lg:px-0">
          <Avatar />
          <span className="min-w-0 flex-1 truncate text-sm font-semibold max-lg:sr-only">{user.name}</span>
          <span className="sr-only">{t('account.menu')}</span>
        </button>
      }
    >
      <MenuLabel>{t('account.theme')}</MenuLabel>
      <MenuRadio {...theme} />
      <MenuSeparator />
      <MenuLabel>{t('account.language')}</MenuLabel>
      <MenuRadio {...language} />
      <MenuSeparator />
      <MenuItem icon={<KeyboardIcon />} shortcut="?" onSelect={onShortcuts}>{t('account.shortcuts')}</MenuItem>
      <MenuItem icon={<LogOutIcon />} onSelect={signOut}>{t('account.logout')}</MenuItem>
    </Menu>
  )
}

// ----- top -----

function TopBar({ wide, onSearch }: { wide: boolean; onSearch: () => void }) {
  const { t } = useTranslation('shell')
  return (
    <div className="sticky top-0 z-30 low:static bg-sheet/92 backdrop-blur-md md:rounded-tl-lg">
      <div className="mx-auto flex h-[var(--top-size)] max-w-[76rem] items-center gap-2 px-4 pt-[env(safe-area-inset-top)] md:px-8">
        <button
          type="button"
          onClick={onSearch}
          className="flex h-11 min-w-0 flex-1 items-center gap-2.5 rounded-full border border-line bg-card pr-2.5 pl-4 text-left text-base text-ink-2 transition-colors duration-150 hover:border-line-strong md:max-w-xl md:text-sm"
        >
          <SearchIcon aria-hidden className="size-[1.125rem] shrink-0" />
          <span className="flex-1 truncate">{t('searchOrAsk')}</span>
          {wide && <span aria-hidden className="flex gap-1"><Kbd>{modKey}</Kbd><Kbd>K</Kbd></span>}
        </button>
        <UploadStatus />
        {wide && (
          <Button asChild className="ml-auto">
            <Link to="/upload"><UploadIcon aria-hidden />{t('nav.upload')}</Link>
          </Button>
        )}
      </div>
    </div>
  )
}

function UploadStatus() {
  const { t } = useTranslation('shell')
  const items = useUploads()
  const running = items.filter((i) => i.state === 'sending' || i.state === 'waiting').length
  const failed = items.filter((i) => i.state === 'failed').length
  if (!running && !failed) return null
  const label = failed ? t('uploads.failed', { count: failed }) : t('uploads.running', { count: running })
  return (
    <Link to="/upload" title={label} className={cn('inline-flex h-10 shrink-0 items-center gap-2 rounded-full px-3 text-sm font-semibold', failed ? 'bg-danger-soft text-danger' : 'bg-fox-soft text-fox-text')}>
      {failed ? <UploadIcon aria-hidden className="size-4" /> : <Spinner className="size-4" />}
      <span className="num" aria-hidden>{failed || running}</span>
      <span className="sr-only">{label}</span>
    </Link>
  )
}

function OfflineBanner() {
  const { t } = useTranslation('shell')
  const online = useOnline()
  if (online) return null
  return (
    <p role="status" className="mx-4 mb-2 flex animate-rise items-center gap-2.5 rounded-md bg-warn-soft px-3.5 py-2.5 text-sm font-medium text-warn md:mx-8">
      <CloudOffIcon aria-hidden className="size-[1.125rem] shrink-0" />
      {t('offline.banner')}
    </p>
  )
}

/** What a group of the sign-on service gives ends some time after the last login. */
export function SignInBanner() {
  const { t } = useTranslation('shell')
  const { signIn } = useMe()
  const href = useRouterState({ select: (s) => s.location.href })
  const { dateTime } = useFormat()
  if (!signIn?.soon) return null
  const text = signIn.access ? 'access' : isPast(signIn.by) ? 'aiPast' : 'ai'
  return (
    <div role="status" className="mx-4 mb-2 md:mx-8">
      <Banner tone="warn" action={<Button asChild size="sm"><a href={loginUrl(href)}>{t('signIn.action')}</a></Button>}>{t(`signIn.${text}`, { date: dateTime(signIn.by) })}</Banner>
    </div>
  )
}

/** Stays until it is used: a toast would go away with the next ones. */
function UpdateBanner() {
  const { t } = useTranslation('shell')
  const reload = update.use()
  return reload && (
    <div role="status" className="mx-4 mb-2 md:mx-8"><Banner action={<Button size="sm" onClick={reload}>{t('update.action')}</Button>}>{t('update.title')}</Banner></div>
  )
}

// ----- phone -----

const barItem = 'flex min-w-0 flex-1 flex-col items-center justify-center gap-1 text-[0.6875rem] font-semibold'

function BottomBar() {
  const { t } = useTranslation('shell')
  const [more, setMore] = useState(false)
  const path = useRouterState({ select: (s) => s.location.pathname })
  const inMore = ['/deadlines', '/stats', '/settings', '/upload'].some((p) => path.startsWith(p))
  const tab = (item: (typeof NAV)[number]) => {
    const Icon = item.icon
    return (
      <Link to={item.to} className={barItem} activeProps={{ className: 'text-fox-text' }} inactiveProps={{ className: 'text-ink-2' }}>
        <span className="relative">
          <Icon aria-hidden className="size-[1.625rem]" />
          <Count of={item.key} className="absolute -top-1.5 left-1/2 ring-2 ring-canvas" />
        </span>
        {t(`nav.${item.key}`)}
      </Link>
    )
  }
  return (
    <>
      <nav aria-label={t('nav.main')} className="fixed inset-x-0 bottom-0 z-40 h-[var(--bar-size)] low:static border-t border-line bg-canvas pb-[env(safe-area-inset-bottom)]">
        <div className="mx-auto flex h-full max-w-lg px-1">
          {tab(NAV[0])}
          {tab(NAV[1])}
          <Link to="/camera" className="relative flex flex-1 flex-col items-center justify-end pb-1.5 text-[0.6875rem] font-semibold text-ink">
            <span className="absolute -top-6 grid size-16 place-items-center rounded-[1.25rem] bg-fox text-on-fox shadow-lift ring-4 ring-canvas transition-transform duration-150 active:scale-95">
              <ScanLineIcon aria-hidden className="size-7" />
            </span>
            {t('nav.scan')}
          </Link>
          {/* The button inherits its colour from here. */}
          <div className={cn(barItem, path.startsWith('/chat') ? 'text-fox-text' : 'text-ink-2')}><BarFox active={path.startsWith('/chat')} className="size-full" /></div>
          <button type="button" onClick={() => setMore(true)} aria-haspopup="dialog" className={cn(barItem, inMore ? 'text-fox-text' : 'text-ink-2')}>
            <span className="relative">
              <MenuIcon aria-hidden className="size-[1.625rem]" />
              <Count of="settings" className="absolute -top-1.5 left-1/2 ring-2 ring-canvas" />
            </span>
            {t('nav.more')}
          </button>
        </div>
      </nav>
      <MoreSheet open={more} onOpenChange={setMore} />
    </>
  )
}

function MoreSheet({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('shell')
  const { user, theme, language } = useAppearance()
  const { signOut, busy } = useSignOut()
  const scope = useScope()
  const scopes = useScopeOptions()
  const close = () => onOpenChange(false)
  const row = 'flex min-h-13 items-center gap-3.5 rounded-md px-3 text-base font-semibold active:bg-press'
  const links: { to: '/upload' | '/deadlines' | '/stats' | '/settings'; icon: ReactNode; label: string }[] = [
    { to: '/upload', icon: <UploadIcon />, label: t('nav.upload') },
    ...[NAV[3], NAV[4], SETTINGS].map((n) => ({ to: n.to, icon: <n.icon />, label: t(`nav.${n.key}`) })),
  ]
  return (
    <Sheet open={open} onOpenChange={onOpenChange} title={user.name} description={user.email}>
      <div className="flex flex-col gap-6">
        <ul className="-mx-2">
          {links.map((l) => (
            <li key={l.to}>
              <Link to={l.to} onClick={close} className={cn(row, '[&_svg]:size-5.5 [&_svg]:text-ink-2')}>{l.icon}<span className="flex-1">{l.label}</span>{l.to === '/settings' && <Count of="settings" />}</Link>
            </li>
          ))}
        </ul>
        <fieldset>
          <legend className="mb-1 text-sm font-semibold text-ink-2">{t('scope.label')}</legend>
          <div className="-mx-2">
            {scopes.map((o) => {
              const on = o.value === (scope ?? 'all')
              return (
                <label key={o.value} className={cn(row, 'min-h-12 cursor-pointer has-focus-visible:outline-2 has-focus-visible:outline-fox', on && 'bg-fox-soft')}>
                  <input type="radio" name="scope" className="sr-only" checked={on} onChange={() => { setScope(o.value === 'all' ? null : o.value); close() }} />
                  <span className="min-w-0 flex-1">{o.label}</span>
                  {on && <CheckIcon aria-hidden className="size-5 text-fox-text" />}
                </label>
              )
            })}
          </div>
        </fieldset>
        <div className="flex flex-col gap-3">
          <Segmented {...theme} label={t('account.theme')} options={theme.options.map((o) => ({ value: o.value, label: o.icon, title: o.label }))} />
          <Segmented {...language} label={t('account.language')} />
        </div>
        <Button variant="secondary" size="lg" icon={<LogOutIcon />} busy={busy} onClick={() => { close(); signOut() }}>{t('account.logout')}</Button>
      </div>
    </Sheet>
  )
}

