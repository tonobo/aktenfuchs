import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { GitMergeIcon, PlusIcon, SearchIcon, Trash2Icon } from 'lucide-react'
import { useId, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys, queries, type Category, type Correspondent, type Tag } from '@/api'
import { useMe } from '@/app/session'
import { useCategoryName } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Button, Combobox, ConfirmDialog, Field, Input, Sheet, Tabs, Textarea, type Option } from '@/ui'
import { Area, canEdit, ColorPicker, COLORS, Loaded, Nothing, OwnerSelect, RowButton, Rows, useAct } from './parts'
import { tagTree, withDescendants } from './tree'

type Kind = 'tag' | 'sender' | 'category'

export function VocabularyArea() {
  const { t } = useTranslation('settings')
  const { tenants, user } = useMe()
  const owners = tenants.filter((x) => x.kind !== 'virtual' && canEdit(x))
  const [tenantId, setTenantId] = useState(user.personalTenantId)
  return (
    <Area title={t('area.vocabulary.title')} description={t('area.vocabulary.text')}>
      <div className="flex flex-col gap-6">
        <OwnerSelect tenants={owners} value={tenantId} onChange={setTenantId} />
        <Tabs
          key={tenantId}
          label={t('area.vocabulary.title')}
          items={[
            { value: 'tag', label: t('words.tag.title'), content: <TagList tenantId={tenantId} /> },
            { value: 'sender', label: t('words.sender.title'), content: <SenderList tenantId={tenantId} /> },
            { value: 'category', label: t('words.category.title'), content: <CategoryList tenantId={tenantId} /> },
          ]}
        />
      </div>
    </Area>
  )
}

/** Explanation, search and the button for a new one, the same on all three tabs. */
function Toolbar({ kind, find, onFind, onAdd }: { kind: Kind; find?: string; onFind?: (text: string) => void; onAdd: () => void }) {
  const { t } = useTranslation('settings')
  return (
    <div className="mb-4 flex flex-col gap-4">
      <p className="max-w-[60ch] text-sm text-ink-2">{t(`words.${kind}.text`)}</p>
      <div className="flex gap-2">
        {onFind && (
          <span className="relative block max-w-xs flex-1">
            <SearchIcon aria-hidden className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-ink-2" />
            <Input type="search" aria-label={t(`words.${kind}.find`)} placeholder={t(`words.${kind}.find`)} value={find} onChange={(e) => onFind(e.target.value)} className="pl-9" />
          </span>
        )}
        <Button icon={<PlusIcon />} onClick={onAdd}>{t(`words.${kind}.add`)}</Button>
      </div>
    </div>
  )
}

const Mark = ({ color, depth = 0 }: { color: string; depth?: number }) => <span aria-hidden className="size-3 shrink-0 rounded-[3px]" style={{ background: color, marginLeft: `${depth * 1.25}rem` }} />
const matches = (text: string, find: string) => text.toLowerCase().includes(find.trim().toLowerCase())

function Count({ n }: { n?: number }) {
  const { t } = useTranslation('settings')
  return n === undefined ? null : <span className="num shrink-0 text-sm text-ink-2">{t('words.documents', { count: n })}</span>
}

// ----- editor -----

/** Edit, merge and delete one word in a sheet. The forms differ, the rest is the same. */
function Editor({ kind, name, isNew, busy, onSave, onClose, archive, merge, onDelete, deleteText, children }: {
  kind: Kind
  name: string
  isNew: boolean
  busy: boolean
  onSave: () => void
  onClose: () => void
  archive?: ReactNode
  merge?: { options: Option[]; busy: boolean; onMerge: (intoId: string) => void; /** what more happens than was asked for: people would see documents by it */ also?: (intoId: string) => string | undefined }
  onDelete?: { busy: boolean; run: () => void }
  deleteText: string
  children: ReactNode
}) {
  const { t } = useTranslation('settings')
  const id = useId()
  const [into, setInto] = useState<string | null>(null)
  const [asking, setAsking] = useState<'merge' | 'delete' | null>(null)
  const also = into ? merge?.also?.(into) : undefined
  const intoName = merge?.options.find((o) => o.value === into)?.label ?? ''
  return (
    <Sheet open onOpenChange={(open) => !open && onClose()} title={isNew ? t(`words.${kind}.new`) : name} footer={<Button type="submit" form={id} variant="primary" busy={busy}>{t(isNew ? 'create' : 'save')}</Button>}>
      <form id={id} noValidate className="flex flex-col gap-6" onSubmit={(e) => { e.preventDefault(); if (!busy) onSave() }}>{children}</form>
      {!isNew && (
        <div className="mt-8 flex flex-col gap-6 border-t border-line pt-6">
          {archive}
          {merge && (
            <div className="flex flex-col gap-3">
              <Field label={t(`words.${kind}.merge`)} hint={t(`words.${kind}.mergeHint`)}>
                <Combobox value={into} onChange={setInto} options={merge.options} placeholder={t('words.mergeWith')} />
              </Field>
              {into && <Button icon={<GitMergeIcon />} className="self-start" onClick={() => setAsking('merge')}>{t('words.mergeButton')}</Button>}
            </div>
          )}
          {onDelete && <Button variant="quiet" icon={<Trash2Icon />} className="-ml-4 self-start text-danger! hover:bg-danger-soft" onClick={() => setAsking('delete')}>{t('delete')}</Button>}
        </div>
      )}
      <ConfirmDialog
        open={asking !== null}
        onOpenChange={(open) => !open && setAsking(null)}
        title={asking === 'merge' ? t('words.mergeTitle', { from: name, into: intoName }) : t('words.deleteTitle', { name })}
        description={asking === 'merge' ? [also, t('words.mergeText', { from: name, into: intoName })].filter(Boolean).join(' ') : deleteText}
        confirmLabel={t(asking === 'merge' ? (also ? 'words.mergeAndShare' : 'words.mergeButton') : 'delete')}
        busy={merge?.busy || onDelete?.busy || false}
        onConfirm={() => (asking === 'merge' ? into && merge?.onMerge(into) : onDelete?.run())}
      />
    </Sheet>
  )
}

const archiveLink = 'self-start text-sm font-semibold text-fox-text hover:underline'

// ----- tags -----

function TagList({ tenantId }: { tenantId: string }) {
  const { t } = useTranslation('settings')
  const tags = useQuery(queries.tags(tenantId))
  const [find, setFind] = useState('')
  const [editing, setEditing] = useState<Tag | 'new' | null>(null)
  return (
    <>
      <Toolbar kind="tag" find={find} onFind={setFind} onAdd={() => setEditing('new')} />
      <Loaded query={tags}>
        {({ items }) => {
          const rows = tagTree(items).filter((r) => matches(r.tag.name, find))
          return (
            <>
              {rows.length ? (
                <Rows>{rows.map(({ tag, depth }) => <RowButton key={tag.id} lead={<Mark color={tag.color} depth={find ? 0 : depth} />} title={tag.name} trail={<Count n={tag.documentCount} />} onClick={() => setEditing(tag)} />)}</Rows>
              ) : (
                <Nothing>{t(find ? 'noMatches' : 'words.tag.none')}</Nothing>
              )}
              {editing && <TagEditor tag={editing === 'new' ? undefined : editing} all={items} tenantId={tenantId} onClose={() => setEditing(null)} />}
            </>
          )
        }}
      </Loaded>
    </>
  )
}

function TagEditor({ tag, all, tenantId, onClose }: { tag?: Tag; all: Tag[]; tenantId: string; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const [name, setName] = useState(tag?.name ?? '')
  const [color, setColor] = useState<string>(tag?.color ?? COLORS.blue)
  const [parentId, setParentId] = useState(tag?.parentId ?? null)
  const [tried, setTried] = useState(false)
  const refresh = [keys.tags(), keys.documents(), keys.shares()]
  const save = useAct(() => (tag ? api.tags.update(tag.id, { name: name.trim(), color, parentId }) : api.tags.create({ tenantId, name: name.trim(), color, parentId })), { refresh, done: t('saved'), onDone: onClose, conflict: t('words.nameTaken') })
  const { mutate: mergeInto, ...merge } = useAct((v: { into: string; share: boolean }) => api.tags.merge(tag?.id ?? '', v.into, v.share), { refresh, done: t('words.merged'), onDone: onClose, silent: ['would_share'] })
  // Refused because people would see more by it: the question stays open and says who. The same button is then a yes.
  const refused = merge.error instanceof ApiError && merge.error.code === 'would_share' ? { into: merge.variables?.into, fields: merge.error.fields } : null
  const also = (into: string) => refused?.into === into ? t(Number(refused.fields.documents) ? 'words.mergeShares' : 'words.mergeSharesNew', { names: refused.fields.with, count: Number(refused.fields.documents) }) : undefined
  const remove = useAct(() => api.tags.remove(tag?.id ?? ''), { refresh, done: t('words.deleted', { name: tag?.name ?? '' }), onDone: onClose })
  const below = tag ? withDescendants(all, tag.id) : new Set<string>()
  const options = (skip: (x: Tag) => boolean) => tagTree(all).filter((r) => !skip(r.tag)).map((r) => ({ value: r.tag.id, label: r.tag.name, color: r.tag.color }))
  return (
    <Editor
      kind="tag"
      name={tag?.name ?? ''}
      isNew={!tag}
      busy={save.isPending}
      onSave={() => { setTried(true); if (name.trim()) save.mutate() }}
      onClose={onClose}
      archive={tag && <Link to="/archive" search={{ tag: [tag.id] }} className={archiveLink}>{t('words.open')}</Link>}
      merge={{ options: options((x) => x.id === tag?.id), busy: merge.isPending, also, onMerge: (into) => mergeInto({ into, share: refused?.into === into }) }}
      onDelete={{ busy: remove.isPending, run: () => remove.mutate() }}
      deleteText={t('words.tag.deleteText', { count: tag?.documentCount ?? 0 })}
    >
      <Field label={t('name')} error={tried && !name.trim() ? t('nameMissing') : undefined}><Input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} /></Field>
      <ColorPicker value={color} onChange={setColor} />
      <Field label={t('words.tag.parent')} hint={t('words.tag.parentHint')}><Combobox value={parentId} onChange={setParentId} options={options((x) => below.has(x.id))} placeholder={t('words.tag.noParent')} /></Field>
    </Editor>
  )
}

// ----- senders -----

function SenderList({ tenantId }: { tenantId: string }) {
  const { t } = useTranslation('settings')
  const senders = useQuery(queries.correspondents(tenantId))
  const [find, setFind] = useState('')
  const [editing, setEditing] = useState<Correspondent | 'new' | null>(null)
  return (
    <>
      <Toolbar kind="sender" find={find} onFind={setFind} onAdd={() => setEditing('new')} />
      <Loaded query={senders}>
        {({ items }) => {
          const rows = items.filter((x) => matches([x.name, ...x.aliases].join('\n'), find)).sort((a, b) => a.name.localeCompare(b.name))
          return (
            <>
              {rows.length ? (
                <Rows>{rows.map((x) => <RowButton key={x.id} title={x.name} sub={x.aliases.length ? t('words.sender.also', { names: x.aliases.join(', ') }) : undefined} trail={<Count n={x.documentCount} />} onClick={() => setEditing(x)} />)}</Rows>
              ) : (
                <Nothing>{t(find ? 'noMatches' : 'words.sender.none')}</Nothing>
              )}
              {editing && <SenderEditor sender={editing === 'new' ? undefined : editing} all={items} tenantId={tenantId} onClose={() => setEditing(null)} />}
            </>
          )
        }}
      </Loaded>
    </>
  )
}

const lines = (s: string) => [...new Set(s.split(/[\n,;]+/).map((x) => x.trim()).filter(Boolean))]

function SenderEditor({ sender, all, tenantId, onClose }: { sender?: Correspondent; all: Correspondent[]; tenantId: string; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const [name, setName] = useState(sender?.name ?? '')
  const [aliases, setAliases] = useState(sender?.aliases.join('\n') ?? '')
  const [domains, setDomains] = useState(sender?.emailDomains.join('\n') ?? '')
  const [ibans, setIbans] = useState(sender?.ibans.map((x) => fmt.iban(x)).join('\n') ?? '')
  const [tried, setTried] = useState(false)
  const refresh = [keys.correspondents(), keys.documents()]
  const body = {
    name: name.trim(),
    aliases: lines(aliases),
    // People paste whole addresses; only the part after the @ identifies a company.
    emailDomains: [...new Set(lines(domains).map((d) => d.replace(/^.*@/, '').toLowerCase()))],
    ibans: lines(ibans).map((i) => i.replace(/\s/g, '').toUpperCase()),
  }
  const save = useAct(() => (sender ? api.correspondents.update(sender.id, body) : api.correspondents.create({ tenantId, ...body })), { refresh, done: t('saved'), onDone: onClose, conflict: t('words.nameTaken') })
  const merge = useAct((into: string) => api.correspondents.merge(sender?.id ?? '', into), { refresh, done: t('words.merged'), onDone: onClose })
  const remove = useAct(() => api.correspondents.remove(sender?.id ?? ''), { refresh, done: t('words.deleted', { name: sender?.name ?? '' }), onDone: onClose })
  return (
    <Editor
      kind="sender"
      name={sender?.name ?? ''}
      isNew={!sender}
      busy={save.isPending}
      onSave={() => { setTried(true); if (name.trim()) save.mutate() }}
      onClose={onClose}
      archive={sender && <Link to="/archive" search={{ correspondent: sender.id }} className={archiveLink}>{t('words.open')}</Link>}
      merge={{ options: all.filter((x) => x.id !== sender?.id).map((x) => ({ value: x.id, label: x.name })), busy: merge.isPending, onMerge: merge.mutate }}
      onDelete={{ busy: remove.isPending, run: () => remove.mutate() }}
      deleteText={t('words.sender.deleteText', { count: sender?.documentCount ?? 0 })}
    >
      <Field label={t('name')} error={tried && !name.trim() ? t('nameMissing') : undefined}><Input value={name} maxLength={200} onChange={(e) => setName(e.target.value)} /></Field>
      <p className="-mb-2 text-sm text-ink-2">{t('words.sender.recognise')}</p>
      <Field label={t('words.sender.aliases')} hint={t('words.sender.aliasesHint')}><Textarea rows={2} className="min-h-16!" value={aliases} onChange={(e) => setAliases(e.target.value)} /></Field>
      <Field label={t('words.sender.domains')}><Textarea rows={2} className="min-h-16!" autoCapitalize="none" spellCheck={false} placeholder={t('words.sender.domainsExample')} value={domains} onChange={(e) => setDomains(e.target.value)} /></Field>
      <Field label={t('words.sender.ibans')}><Textarea rows={2} className="num min-h-16!" spellCheck={false} value={ibans} onChange={(e) => setIbans(e.target.value)} /></Field>
    </Editor>
  )
}

// ----- categories -----

function CategoryList({ tenantId }: { tenantId: string }) {
  const { t } = useTranslation('settings')
  const categories = useQuery(queries.categories(tenantId))
  const nameOf = useCategoryName()
  const [editing, setEditing] = useState<Category | 'new' | null>(null)
  return (
    <>
      <Toolbar kind="category" onAdd={() => setEditing('new')} />
      <Loaded query={categories}>
        {({ items }) => (
          <>
            {items.length ? <Rows>{items.map((x) => <RowButton key={x.id} lead={<Mark color={x.color} />} title={nameOf(x)} onClick={() => setEditing(x)} />)}</Rows> : <Nothing>{t('words.category.none')}</Nothing>}
            {editing && <CategoryEditor category={editing === 'new' ? undefined : editing} all={items} tenantId={tenantId} onClose={() => setEditing(null)} />}
          </>
        )}
      </Loaded>
    </>
  )
}

function CategoryEditor({ category, all, tenantId, onClose }: { category?: Category; all: Category[]; tenantId: string; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const nameOf = useCategoryName()
  const shown = category ? nameOf(category) : ''
  // The app translates built-in names, so changing one would have no effect.
  const builtIn = Boolean(category?.key)
  const [name, setName] = useState(shown)
  const [color, setColor] = useState<string>(category?.color ?? COLORS.blue)
  const [tried, setTried] = useState(false)
  const refresh = [keys.categories(), keys.documents(), keys.stats()]
  const save = useAct(() => (category ? api.categories.update(category.id, { ...(builtIn ? {} : { name: name.trim() }), color }) : api.categories.create({ tenantId, name: name.trim(), color })), { refresh, done: t('saved'), onDone: onClose, conflict: t('words.nameTaken') })
  const merge = useAct((into: string) => api.categories.merge(category?.id ?? '', into), { refresh, done: t('words.merged'), onDone: onClose })
  const remove = useAct(() => api.categories.remove(category?.id ?? ''), { refresh, done: t('words.deleted', { name: shown }), onDone: onClose })
  return (
    <Editor
      kind="category"
      name={shown}
      isNew={!category}
      busy={save.isPending}
      onSave={() => { setTried(true); if (name.trim()) save.mutate() }}
      onClose={onClose}
      archive={category && <Link to="/archive" search={{ category: category.id }} className={archiveLink}>{t('words.open')}</Link>}
      merge={builtIn ? undefined : { options: all.filter((x) => x.id !== category?.id).map((x) => ({ value: x.id, label: nameOf(x), color: x.color })), busy: merge.isPending, onMerge: merge.mutate }}
      onDelete={builtIn ? undefined : { busy: remove.isPending, run: () => remove.mutate() }}
      deleteText={t('words.category.deleteText')}
    >
      {builtIn ? <p className="text-sm text-ink-2">{t('words.category.builtIn')}</p> : <Field label={t('name')} error={tried && !name.trim() ? t('nameMissing') : undefined}><Input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} /></Field>}
      <ColorPicker value={color} onChange={setColor} />
    </Editor>
  )
}
