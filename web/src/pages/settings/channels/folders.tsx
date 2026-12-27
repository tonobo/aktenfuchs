import { useQuery } from '@tanstack/react-query'
import { FolderPlusIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type MailboxRef, type MailFolder, type MailProvider } from '@/api'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Banner, Button, errorText, Field, Input, Skeleton } from '@/ui'
import { useAct } from '../parts'
import { OWN_FOLDERS, problemOf } from './providers'
import { useAdvice } from './signin'

const FILTER_FROM = 10
/** All folders but drafts, sent mails, junk and trash. */
export const ALL_FOLDERS = '*'
const same = (a: string, b: string) => a.toLowerCase() === b.toLowerCase()
/** The inbox may have a name of its own at the server. */
const isFolder = (name: string, f: MailFolder) => same(name, f.name) || (f.role === 'inbox' && same(name, 'INBOX'))

/** Where to start: a folder made for this, otherwise the inbox. */
export const suggestFolder = (folders: readonly MailFolder[]) =>
  OWN_FOLDERS.map((own) => folders.find((f) => same(f.name, own))).find(Boolean)?.name ?? folders.find((f) => f.role === 'inbox')?.name ?? folders[0]?.name

/** The folders of a mailbox, or labels at Gmail, and a quick way to a new one. */
export function FolderPicker({ mailbox, provider, value, everything, several, onChange }: { mailbox: MailboxRef; provider?: MailProvider; value: readonly string[]; /** offers all folders at once */ everything?: boolean; /** more than one can be chosen */ several?: boolean; onChange: (folders: string[]) => void }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const advice = useAdvice()
  const group = useId()
  const [filter, setFilter] = useState('')
  const [asking, setAsking] = useState(false)
  const [name, setName] = useState('')
  const folders = useQuery(queries.mailFolders(mailbox))
  const label = provider === 'gmail' ? 'label' : 'folder'
  // All folders at once and single ones exclude each other.
  const pick = (name: string) => onChange(several && name !== ALL_FOLDERS ? [...value.filter((v) => v !== ALL_FOLDERS && !same(v, name)), name] : [name])
  const create = useAct((n: string) => api.mailFolders.create(mailbox, n), {
    refresh: [keys.mailboxes(mailbox.id, 'folders')],
    fields: ['name'],
    onDone: (_r, n) => { setAsking(false); setName(''); setFilter(''); pick(n) },
  })
  if (folders.error) {
    const problem = problemOf(folders.error)
    return <Banner tone="danger" action={<Button size="sm" onClick={() => void folders.refetch()}>{t('retry')}</Button>}>{problem ? advice(problem, provider) : errorText(folders.error)}</Banner>
  }
  if (!folders.data) return <div role="status" aria-label={t('mailbox.foldersLoading')} className="flex flex-col gap-2"><Skeleton className="h-12" /><Skeleton className="h-12" /><Skeleton className="h-12" /></div>
  // One that is gone is shown too, or nobody could take it off.
  const gone = several ? value.filter((v) => v !== ALL_FOLDERS && !folders.data.items.some((f) => isFolder(v, f))) : []
  const all: MailFolder[] = [...gone.map((name) => ({ name, mails: null })), ...folders.data.items]
  const isOn = (f: MailFolder) => value.some((v) => isFolder(v, f))
  const shown = [...(everything ? [{ name: ALL_FOLDERS, mails: null, role: undefined }] : []), ...all].filter((f) => f.name === ALL_FOLDERS || f.name.toLowerCase().includes(filter.trim().toLowerCase()))
  const missing = [t('mailbox.ownFolder'), t('mailbox.receipts')].filter((n) => !all.some((f) => same(f.name, n)))
  const add = () => { if (name.trim() && !create.isPending) create.mutate(name.trim()) }
  return (
    <div className="flex flex-col gap-4">
      {all.length > FILTER_FROM && <Input value={filter} onChange={(e) => setFilter(e.target.value)} placeholder={t('mailbox.filter')} aria-label={t('mailbox.filter')} />}
      <fieldset>
        <legend className="sr-only">{t(`mailbox.${label}`)}</legend>
        <div className="flex max-h-80 flex-col divide-y divide-line overflow-y-auto rounded-md border border-line bg-card">
          {shown.map((f) => (
            <label key={f.name} className={cn('flex min-h-12 shrink-0 cursor-pointer items-center gap-3 px-3.5 py-2.5 text-sm transition-colors duration-150 has-focus-visible:outline-2 has-focus-visible:-outline-offset-2 has-focus-visible:outline-fox', isOn(f) ? 'bg-fox-soft' : 'hover:bg-hover')}>
              <input type={several ? 'checkbox' : 'radio'} name={group} className="size-4.5 shrink-0 accent-fox" checked={isOn(f)} onChange={(e) => (e.target.checked ? pick(f.name) : onChange(value.filter((v) => !isFolder(v, f))))} />
              <span className="min-w-0 flex-1 font-semibold break-words">{f.name === ALL_FOLDERS ? t('mailbox.allFolders') : f.role === 'inbox' ? t('mailbox.inbox') : f.name}</span>
              {f.mails !== null && <span className="num shrink-0 text-ink-2">{t('mailbox.mails', { count: f.mails, number: fmt.number(f.mails) })}</span>}
            </label>
          ))}
          {!shown.length && <p className="px-3.5 py-3 text-sm text-ink-2">{t('mailbox.noFolder')}</p>}
        </div>
      </fieldset>
      <div className="flex flex-wrap gap-2">
        {missing.map((n) => <Button key={n} size="sm" icon={<FolderPlusIcon />} disabled={create.isPending} onClick={() => create.mutate(n)}>{t(`mailbox.create_${label}`, { name: n })}</Button>)}
        <Button size="sm" variant="quiet" aria-expanded={asking} onClick={() => setAsking(!asking)}>{t('mailbox.createOther')}</Button>
      </div>
      {asking && (
        <div className="flex items-end gap-2">
          <Field label={t('mailbox.newName')} className="flex-1" error={create.isError ? t('config.error.invalid') : undefined}>
            <Input value={name} maxLength={100} onChange={(e) => { create.reset(); setName(e.target.value) }} onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); add() } }} />
          </Field>
          <Button busy={create.isPending} onClick={add}>{t('mailbox.createIt')}</Button>
        </div>
      )}
    </div>
  )
}
