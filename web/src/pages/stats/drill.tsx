import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { queries, type DocumentFilter } from '@/api'
import { useScope } from '@/app/scope'
import { toast, toastError } from '@/ui'
import { matchingId } from './data'

type Row = { kind: 'category' | 'correspondent'; id: string | null; key?: string | null; name: string }
type Range = { from: string; to: string }

export type Drill = ReturnType<typeof useDrill>

/** Opens the documents behind a bar in the archive, with the same period and owner. */
export function useDrill({ from, to }: Range, own: boolean) {
  const { t } = useTranslation('stats')
  const client = useQueryClient()
  const navigate = useNavigate()
  const scope = useScope()
  const open = (filter: DocumentFilter) => void navigate({ to: '/archive', search: { from, to, ...(own ? { own: 1 } : {}), ...filter } })

  // Several owners have an entry of this name. The archive finds all of them with any one id.
  const find = useMutation({
    mutationFn: async ({ row }: { row: Row; range: Range }): Promise<string | undefined> => {
      if (row.id) return row.id
      const { items } = await (row.kind === 'category' ? client.fetchQuery(queries.categories(scope)) : client.fetchQuery(queries.correspondents(scope)))
      return matchingId(row, items)
    },
    onSuccess: (id, { row, range }) => {
      if (id) return open({ ...range, [row.kind]: id })
      toast({ title: t('drill.sharedOnly') })
      open({ ...range, shared: 'with_me', own: undefined })
    },
    onError: toastError,
  })

  return {
    openRow: (row: Row, range: Range = { from, to }) => !find.isPending && find.mutate({ row, range }),
    openRange: ({ from, to }: Range, more: DocumentFilter = {}) => open({ from, to, ...more }),
  }
}
