import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { SearchIcon, Trash2Icon } from 'lucide-react'
import { useDeferredValue, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Deadline, type Document } from '@/api'
import { DocumentByline, DocumentThumb } from '@/components/document'
import { localDay, useFormat } from '@/lib/format'
import { Button, Dialog, Field, FilterChip, Input, Skeleton, toast, toastError, toastUndo } from '@/ui'

export type ReminderTarget = { id: string; title: string }

const PRESETS = [['tomorrow', 1], ['week', 7], ['month', 30], ['quarter', 90]] as const

/** Creates a reminder, or changes the one in `edit`. Give it a new `key` each time it opens, so that it starts empty. */
export function ReminderDialog({ open, onOpenChange, target, edit }: { open: boolean; onOpenChange: (open: boolean) => void; target?: ReminderTarget; edit?: Deadline }) {
  const { t } = useTranslation('deadlines')
  const { date: formatDate } = useFormat()
  const client = useQueryClient()
  const [doc, setDoc] = useState(target)
  const [date, setDate] = useState(edit?.date ?? localDay(7))
  const [note, setNote] = useState(edit?.note ?? '')
  const formId = useId()
  const [tried, setTried] = useState(false)
  const refresh = () => void client.invalidateQueries({ queryKey: keys.deadlines() })
  const save = useMutation({
    mutationFn: (body: { documentId: string; date: string; note: string }) =>
      edit ? api.deadlines.update(edit.id, { date: body.date, note: body.note }) : api.deadlines.create(body),
    onSuccess: () => {
      refresh()
      toast({ title: t(edit ? 'reminder.changed' : 'reminder.created', { date: formatDate(date) }), tone: 'success' })
      onOpenChange(false)
    },
    onError: toastError,
  })
  const remove = useMutation({
    mutationFn: (item: Deadline) => api.deadlines.remove(item.id),
    onSuccess: (_, { documentId, date, note = '' }) => {
      refresh()
      onOpenChange(false)
      toastUndo(t('reminder.deleted'), () => void api.deadlines.create({ documentId, date, note }).catch(toastError).finally(refresh))
    },
    onError: toastError,
  })
  // A reminder from yesterday may keep its day while its text changes.
  const past = date < localDay() && date !== edit?.date
  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      title={t(edit ? 'reminder.editTitle' : 'reminder.title')}
      description={edit ? undefined : t('reminder.text')}
      footer={
        <>
          {edit && <Button variant="quiet" icon={<Trash2Icon />} className="mr-auto text-danger! hover:bg-danger-soft" busy={remove.isPending} onClick={() => remove.mutate(edit)}>{t('reminder.delete')}</Button>}
          <Button type="submit" form={formId} variant="primary" busy={save.isPending}>{t(edit ? 'reminder.saveChange' : 'reminder.save')}</Button>
        </>
      }
    >
      <form
        id={formId}
        noValidate
        className="flex flex-col gap-5"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (doc && date && !past && !save.isPending) save.mutate({ documentId: doc.id, date, note: note.trim() })
        }}
      >
        {doc ? (
          <div className="flex flex-col gap-1.5">
            <span className="text-sm font-semibold">{t(edit ? 'reminder.about' : 'reminder.document')}</span>
            <div className="flex min-h-11 items-center gap-2 rounded-md bg-press py-1 pr-1 pl-3">
              <span className="min-w-0 flex-1 text-sm font-medium">{doc.title}</span>
              {!edit && <Button variant="quiet" size="sm" onClick={() => setDoc(undefined)}>{t('reminder.change')}</Button>}
            </div>
          </div>
        ) : (
          <DocumentPicker error={tried ? t('reminder.documentMissing') : undefined} onPick={(d) => setDoc({ id: d.id, title: d.title })} />
        )}
        <Field label={t('reminder.date')} error={tried && (!date || past) ? t('reminder.datePast') : undefined}>
          <Input type="date" min={localDay()} value={date} onChange={(e) => setDate(e.target.value)} />
        </Field>
        <div className="-mt-2 flex flex-wrap gap-2">
          {PRESETS.map(([key, days]) => (
            <FilterChip key={key} active={date === localDay(days)} onClick={() => setDate(localDay(days))}>{t(`reminder.in.${key}`)}</FilterChip>
          ))}
        </div>
        <Field label={t('reminder.note')}>
          <Input value={note} maxLength={200} placeholder={t('reminder.notePlaceholder')} onChange={(e) => setNote(e.target.value)} />
        </Field>
      </form>
    </Dialog>
  )
}

/** Search over all documents; the latest ones are offered before anything is typed. */
function DocumentPicker({ onPick, error }: { onPick: (doc: Document) => void; error?: string }) {
  const { t } = useTranslation('deadlines')
  const [text, setText] = useState('')
  const q = useDeferredValue(text.trim())
  const searching = q.length > 1
  const latest = useQuery({ queryKey: [...keys.documents(), 'latest'], queryFn: ({ signal }) => api.documents.list({ limit: 8 }, signal) })
  const found = useQuery(queries.quickSearch(q))
  const { data, isPending } = searching ? { data: found.data?.documents, isPending: found.isPending } : { data: latest.data?.items.filter((d) => d.status !== 'processing'), isPending: latest.isPending }
  return (
    <div className="flex flex-col gap-2">
      <Field label={t('reminder.document')} error={error}>
        <span className="relative block">
          <SearchIcon aria-hidden className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-ink-2" />
          <Input type="search" autoComplete="off" value={text} placeholder={t('reminder.search')} onChange={(e) => setText(e.target.value)} className="pl-9" />
        </span>
      </Field>
      <ul aria-label={t(searching ? 'reminder.results' : 'reminder.latest')} className="-mx-2 flex flex-col">
        {data?.slice(0, 4).map((d) => (
          <li key={d.id}>
            <button type="button" onClick={() => onPick(d)} className="flex w-full items-center gap-3 rounded-sm px-2 py-1.5 text-left hover:bg-hover">
              <DocumentThumb doc={d} size="sm" className="w-8" />
              <span className="min-w-0 flex-1">
                <span className="block truncate text-sm font-semibold">{d.title}</span>
                <DocumentByline doc={d} />
              </span>
            </button>
          </li>
        ))}
        {isPending && [0, 1, 2].map((i) => <li key={i} className="p-2"><Skeleton className="h-10" /></li>)}
      </ul>
      {searching && data?.length === 0 && <p role="status" className="text-sm text-ink-2">{t('reminder.nothing')}</p>}
    </div>
  )
}
