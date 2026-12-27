import { useQueryClient } from '@tanstack/react-query'
import { keys, type StackPart } from '@/api'
import { useWritableTenants } from '@/app/session'
import { DocumentThumb, TenantLabel } from '@/components/document'

export function useRefresh() {
  const client = useQueryClient()
  return () => {
    for (const queryKey of [keys.stacks(), keys.duplicates(), keys.documents(), keys.tips(), keys.me()]) void client.invalidateQueries({ queryKey })
  }
}

export function Sheet({ part, tenantId, size }: { part: StackPart; tenantId: string; size: 'sm' | 'lg' }) {
  return <DocumentThumb size={size} doc={{ hasEInvoice: false, ...part, tenantId, status: 'filed' }} />
}

/** Whose documents these are, if there can be a doubt. */
export function Owner({ id }: { id: string }) {
  const tenants = useWritableTenants()
  const owner = tenants.find((x) => x.id === id)
  return owner && tenants.length > 1 ? <span className="text-sm text-ink-2"><TenantLabel tenant={owner} /></span> : null
}
