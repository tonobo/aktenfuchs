import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { ArrowDownIcon, ArrowUpIcon, XIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys } from '@/api'
import { Button, Dialog, IconButton, toast, toastError } from '@/ui'
import { DocumentPicker } from './background'

type Part = { id: string; title: string }

/** Puts several documents behind each other, in an order people choose. */
export function MergeDialog({ docs, open, onOpenChange, onDone, join }: { docs: Part[]; open: boolean; onOpenChange: (open: boolean) => void; onDone?: () => void; /** Joins a proposal: nothing can be added, and the page stays. */ join?: (ids: string[]) => Promise<unknown> }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const [parts, setParts] = useState<Part[]>(() => docs.map(({ id, title }) => ({ id, title })))
  const navigate = useNavigate()
  const merge = useMutation({
    mutationFn: async () => {
      const ids = parts.map((p) => p.id)
      if (!join) return (await api.documents.merge(ids)).ids[0]
      await join(ids)
    },
    onSuccess: (id) => {
      onOpenChange(false)
      onDone?.()
      toast({ title: t('merge.done') })
      if (id) void navigate({ to: '/documents/$documentId', params: { documentId: id } })
    },
    onError: toastError,
    onSettled: () => {
      for (const queryKey of [keys.documents(), keys.stacks(), keys.tips()]) void client.invalidateQueries({ queryKey })
    },
  })
  const shift = (i: number, by: 1 | -1) => setParts((p) => {
    const next = [...p]
    const [moved] = next.splice(i, 1)
    if (moved) next.splice(i + by, 0, moved)
    return next
  })
  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title={t('merge.title')}
      description={t('merge.text')}
      footer={<Button variant="primary" disabled={parts.length < 2} busy={merge.isPending} onClick={() => merge.mutate()}>{t('merge.action', { count: parts.length })}</Button>}
    >
      <ol className="mb-5 divide-y divide-line">
        {parts.map((p, i) => (
          <li key={p.id} className="flex min-h-12 items-center gap-1">
            <span className="num w-7 shrink-0 text-sm text-ink-2">{i + 1}.</span>
            <span className="min-w-0 flex-1 py-2 text-sm font-semibold">{p.title}</span>
            <IconButton label={t('merge.up', { title: p.title })} disabled={i === 0} onClick={() => shift(i, -1)}><ArrowUpIcon /></IconButton>
            <IconButton label={t('merge.down', { title: p.title })} disabled={i === parts.length - 1} onClick={() => shift(i, 1)}><ArrowDownIcon /></IconButton>
            {(docs.length > 1 ? parts.length > 1 : p.id !== docs[0]?.id) && <IconButton label={t('merge.remove', { title: p.title })} onClick={() => setParts((x) => x.filter((y) => y.id !== p.id))}><XIcon /></IconButton>}
          </li>
        ))}
      </ol>
      {!join && <DocumentPicker key={parts.length} label={t('merge.add')} exclude={parts.map((p) => p.id)} onPick={(d) => setParts((p) => [...p, { id: d.id, title: d.title }])} />}
    </Dialog>
  )
}
