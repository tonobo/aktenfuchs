import { createStore } from '@/lib/store'
import { useMe } from './session'

const KEY = 'af-scope'
function stored(): string | null {
  try {
    return sessionStorage.getItem(KEY)
  } catch {
    return null
  }
}
const scope = createStore<string | null>(stored())

let onChange: (tenantId: string | null) => void = () => {}
/** Set by the router, which keeps the choice in the address of the pages it applies to. */
export const handleScope = (fn: (tenantId: string | null) => void) => void (onChange = fn)

function put(tenantId: string | null) {
  scope.set(tenantId)
  try {
    if (tenantId) sessionStorage.setItem(KEY, tenantId)
    else sessionStorage.removeItem(KEY)
  } catch {
    // The choice then lasts until the page is reloaded.
  }
}

export function setScope(tenantId: string | null) {
  put(tenantId)
  onChange(tenantId)
}

/**
 * Brings the choice and the `tenant` of an address together when a page opens. An address
 * that names an owner decides, so that links can be shared. Returns what the address has to
 * say instead, or undefined when it is right.
 */
export function syncScope(tenant: string | undefined, owners: readonly string[]): { tenant?: string } | undefined {
  const now = scope.get()
  if (tenant && owners.includes(tenant)) {
    if (tenant !== now) put(tenant)
    return undefined
  }
  const wanted = now && owners.includes(now) ? now : undefined
  return wanted === tenant ? undefined : { tenant: wanted }
}

/**
 * Whose documents to show, chosen in the sidebar. `undefined` means everything the
 * user may see. Pass it as `tenant` to lists, search and statistics.
 */
export function useScope(): string | undefined {
  const chosen = scope.use()
  const { tenants } = useMe()
  return tenants.some((t) => t.id === chosen && t.kind !== 'virtual') ? (chosen ?? undefined) : undefined
}
