import { QueryCache, QueryClient, useMutation, useQuery, useQueryClient, useSuspenseQuery, type QueryKey } from '@tanstack/react-query'
import { api, ApiError, handleLostSession, isAway, isSignedOut, keys, queries, type Me, type Tenant, type User } from '@/api'
import { setLang } from '@/i18n'
import { dropForeignPush, signOutPush } from '@/lib/push'
import { createStore } from '@/lib/store'
import { clearIncoming, startUploads } from '@/lib/upload'
import { dropSignedOutToasts, toastError } from '@/ui/toast'
import { applyTheme } from './theme'
import { hasTyped, isGuarding, stopGuarding } from './unsaved'
import { followWrites } from './writes'

const ME_KEY = 'af-me'
/** Instead of a profile. Tells other tabs that nobody has signed out, so they may keep what was typed. */
const EXPIRED = ''

/** `expired`: comes back to this page. `waiting`: also, but an admin has to let the person in again. `out`: signed out. `other`: this browser now belongs to somebody else. */
export type Ending = 'expired' | 'waiting' | 'out' | 'other'
let onEnd: (how: Ending) => void = () => {}
/** Set by the router, which loads the app anew: nothing of one person may stay in memory for the next. */
export const handleSignedOut = (fn: (how: Ending) => void) => void (onEnd = fn)

const cleanups = new Set<() => void>()
/** For state outside React and the query cache that belongs to the user. Runs when the session ends. */
export const onSessionEnd = (fn: () => void) => void cleanups.add(fn)

/** Who this tab works for. */
let userId: string | null = null

// Without a profile nobody was signed in here, as on the login page.
handleLostSession((err) => {
  if (queryClient.getQueryData(keys.me())) void endSession(err.code === 'unauthorized' ? 'expired' : 'waiting')
})

/** Every answer of `/me` tells who is signed in. Another tab may have changed that. */
function onAnswer(data: unknown, query: { queryKey: QueryKey }) {
  if (query.queryKey[0] === keys.me()[0] && userId && (data as Me).user.id !== userId) void endSession('other')
}

export const queryClient: QueryClient = new QueryClient({
  queryCache: new QueryCache({ onSuccess: onAnswer }),
  defaultOptions: {
    queries: {
      staleTime: 15_000,
      // Without this, requests hang silently while offline instead of saying so.
      networkMode: 'always',
      retry: (count, err) => count < 2 && err instanceof ApiError && (err.code === 'ai_unavailable' || err.code === 'rate_limited' || err.code === 'ai_busy'),
    },
    mutations: { networkMode: 'always' },
  },
})

followWrites(queryClient.getMutationCache())

/** The session is over, but the page stays with what was typed on it, until the person has signed in again. */
export const signInAgain = createStore(false)
/** A field whose text was refused with the session takes it back first. */
const SETTLE_MS = 50

async function endSession(how: Ending) {
  if (!isGuarding()) return
  if (how === 'expired') {
    await new Promise((resolve) => setTimeout(resolve, SETTLE_MS))
    if (!isGuarding()) return
    if (hasTyped()) {
      forgetMe(how)
      return signInAgain.set(true)
    }
  }
  await leave(how)
}

/** Goes on with the page if the same person has signed in again, in another tab. */
export async function resumeSession() {
  if (!signInAgain.get()) return
  const me = await api.me.get()
  if (me.user.id !== userId) return endSession('other')
  signInAgain.set(false)
  dropSignedOutToasts()
  await acceptMe(me)
  await queryClient.invalidateQueries()
}
/** Lets go of what was typed. */
export const giveUpSession = () => leave('expired')

async function leave(how: Ending) {
  if (!isGuarding()) return
  stopGuarding()
  userId = null
  // The record may already be that of the next person.
  if (how !== 'other') forgetMe(how)
  cleanups.forEach((fn) => fn())
  queryClient.clear()
  try {
    sessionStorage.clear()
  } catch {
    // Nothing was stored then.
  }
  // Storage must not hold up leaving.
  await Promise.race([Promise.allSettled([clearIncoming(), startUploads(null)]), new Promise((resolve) => setTimeout(resolve, 1000))])
  onEnd(how)
}

/** Follows what other tabs do: signing out and signing in as somebody else end this tab's session too. */
export function watchUser() {
  window.addEventListener('storage', (e) => {
    if ((e.key !== ME_KEY && e.key !== null) || !userId) return
    const next = e.key && e.newValue ? (JSON.parse(e.newValue) as Me).user.id : null
    if (next === userId) void resumeSession().catch(() => undefined)
    else void endSession(next ? 'other' : e.newValue === EXPIRED ? 'expired' : 'out')
  })
  // "Back" can bring a page to life again that was left when signing out.
  window.addEventListener('pageshow', (e) => e.persisted && !isGuarding() && location.reload())
}

function forgetMe(how: Ending) {
  try {
    if (how === 'out') localStorage.removeItem(ME_KEY)
    else localStorage.setItem(ME_KEY, EXPIRED)
  } catch {
    // Nothing was stored then.
  }
}

/** Applies what the profile says about the interface and remembers it for offline starts. */
export async function acceptMe(me: Me) {
  userId = me.user.id
  queryClient.setQueryData(keys.me(), me)
  try {
    localStorage.setItem(ME_KEY, JSON.stringify(me))
  } catch {
    // Offline starts then show the offline page.
  }
  applyTheme(me.user.theme)
  await setLang(me.user.locale)
  void startUploads(me.user.id).catch(() => undefined)
  void dropForeignPush().catch(() => undefined)
}

/**
 * The signed-in user. Without a connection the last known profile is used, so
 * that people can still take pictures and queue uploads.
 */
export async function loadMe(): Promise<Me> {
  const cached = queryClient.getQueryData<Me>(keys.me())
  if (cached) return cached
  try {
    const me = await queryClient.fetchQuery(queries.me())
    await acceptMe(me)
    return me
  } catch (err) {
    // The session is over: a later start without a connection must not show this person's profile.
    if (isSignedOut(err)) forgetMe('expired')
    if (!isAway(err)) throw err
    let stored: string | null = null
    try {
      stored = localStorage.getItem(ME_KEY)
    } catch {
      // Same as nothing stored.
    }
    if (!stored) throw err
    const me = JSON.parse(stored) as Me
    await acceptMe(me)
    // Marked as old, so it is fetched again as soon as something needs it.
    await queryClient.invalidateQueries({ queryKey: keys.me(), refetchType: 'none' })
    return me
  }
}

/** Below the app layout the user is always there. */
export const useMe = (): Me => useSuspenseQuery(queries.me()).data

/** The tenants of the user with their members, whom `/me` does not name. Until they are here nobody knows them. */
export function useTenants(): Tenant[] {
  const { tenants } = useMe()
  return useQuery(queries.tenants()).data?.items ?? tenants
}

/** Tenants that can own documents and in which the user may change something: upload and move targets. */
export function useWritableTenants(): Tenant[] {
  return useMe().tenants.filter((t) => t.kind !== 'virtual' && (t.role === 'editor' || t.role === 'admin'))
}

/** Changes the profile at once and takes it back when the server refuses. */
export function useUpdateMe() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (body: Partial<Pick<User, 'name' | 'locale' | 'theme' | 'mascot'>>) => api.me.update(body),
    onMutate: (body) => {
      const before = client.getQueryData<Me>(keys.me())
      if (before) client.setQueryData<Me>(keys.me(), { ...before, user: { ...before.user, ...body } })
      if (body.theme) applyTheme(body.theme)
      if (body.locale) void setLang(body.locale)
      return before
    },
    onSuccess: acceptMe,
    onError: (err, _body, before) => {
      if (before) void acceptMe(before)
      toastError(err)
    },
  })
}

export function useLogout() {
  return useMutation({ mutationFn: () => signOutPush(api.auth.logout), onSuccess: () => endSession('out'), onError: toastError })
}
