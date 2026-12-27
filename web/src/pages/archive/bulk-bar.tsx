import { useQuery } from '@tanstack/react-query'
import { ArchiveRestoreIcon, CombineIcon, EllipsisIcon, FolderInputIcon, RefreshCwIcon, TagIcon, TagsIcon, Trash2Icon, UsersIcon, XIcon } from 'lucide-react'
import { lazy, Suspense, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { queries, type Document, type Share } from '@/api'
import { useDocumentActions } from '@/app/document-actions'
import { useWritableTenants } from '@/app/session'
import { NoAiIcon } from '@/components/document'
import { MoveNotes } from '@/components/document/move-notes'
import { useFormat } from '@/lib/format'
import { Banner, Button, ConfirmDialog, Dialog, IconButton, Menu, MenuItem, Segmented, type Option } from '@/ui'
import { allowed, useBulk, type Bulk } from './bulk'
import { MIME, mergeByName } from './filters/model'
import { PickList } from './filters/pick-list'
import type { Selection } from './selection'

const MergeDialog = lazy(() => import('@/pages/document/merge-dialog').then((m) => ({ default: m.MergeDialog })))

type Task = 'merge' | 'tag' | 'untag' | 'share' | 'move' | 'reprocess' | 'destroy'
/** Reading a few documents again costs next to nothing and needs no question. */
const FEW = 5

/** What can be done with the chosen documents. Sits above the mobile bar and its scan button. */
export function BulkBar({ chosen, trash, onClear, extra }: { chosen: Selection; trash: boolean; onClear: () => void; extra?: ReactNode }) {
  const { t } = useTranslation('archive')
  const [task, setTask] = useState<Task | null>(null)
  const bulk = useBulk(() => {
    setTask(null)
    onClear()
  })
  const actions = useDocumentActions()
  const docs = [...chosen.values()]
  const { own, mergeable } = allowed(docs, bulk.writable)
  const none = own.length === 0
  const paid = own.filter((d) => d.aiPolicy !== 'none').length
  const ids = own.map((d) => d.id)
  const hint = none ? t('bulk.notYours') : undefined
  const dialog = { onClose: () => setTask(null), docs, own, bulk }
  return (
    <>
      <div className="pointer-events-none sticky bottom-[calc(var(--bar-h)+2rem)] z-20 mt-6 flex justify-center md:bottom-5">
        <div role="toolbar" aria-label={t('bulk.label')} className="pointer-events-auto flex w-full animate-rise items-center gap-0.5 rounded-lg bg-card p-1.5 shadow-float md:w-auto md:max-w-full md:gap-1">
          <IconButton label={t('select.end')} onClick={onClear}><XIcon /></IconButton>
          <span role="status" className="num mr-auto pl-0.5 text-sm font-semibold whitespace-nowrap md:pr-4">{t('select.count', { count: docs.length })}</span>
          {extra}
          {trash ? (
            <>
              <Action icon={<ArchiveRestoreIcon />} label={t('bulk.restore')} disabled={none} title={hint} onClick={() => { actions.restore(ids); onClear() }} />
              <Action icon={<Trash2Icon />} label={t('bulk.destroy')} disabled={none} title={hint} onClick={() => setTask('destroy')} />
            </>
          ) : (
            <>
              <Action icon={<TagIcon />} label={t('bulk.tag')} disabled={docs.length === 0} onClick={() => setTask('tag')} />
              <Action icon={<UsersIcon />} label={t('bulk.share')} disabled={none} title={hint} onClick={() => setTask('share')} />
              <Action icon={<FolderInputIcon />} label={t('bulk.move')} disabled={none} title={hint} onClick={() => setTask('move')} />
              <Action icon={<Trash2Icon />} label={t('bulk.trash')} disabled={none} title={hint} onClick={() => { actions.trash(ids); onClear() }} />
              <Menu side="top" trigger={<IconButton label={t('more')} disabled={docs.length === 0}><EllipsisIcon /></IconButton>}>
                <MenuItem icon={<TagsIcon />} disabled={!docs.some((d) => d.tags.length)} onSelect={() => setTask('untag')}>{t('bulk.untag')}</MenuItem>
                <MenuItem icon={<CombineIcon />} disabled={!mergeable || own.length !== docs.length} onSelect={() => setTask('merge')}>{t('bulk.merge')}</MenuItem>
                <MenuItem icon={<NoAiIcon />} disabled={!own.some((d) => d.aiPolicy !== 'none')} onSelect={() => void bulk.withoutAi(own)}>{t('domain:noAi')}</MenuItem>
                <MenuItem icon={<RefreshCwIcon />} disabled={none} onSelect={() => (paid > FEW ? setTask('reprocess') : void bulk.reprocess(own))}>{t('bulk.reprocess')}</MenuItem>
              </Menu>
            </>
          )}
        </div>
      </div>
      <Suspense>{task === 'merge' && <MergeDialog docs={own} open onOpenChange={(o) => !o && setTask(null)} onDone={onClear} />}</Suspense>
      {task === 'tag' && <TagDialog {...dialog} />}
      {task === 'untag' && <UntagDialog {...dialog} />}
      {task === 'share' && <ShareDialog {...dialog} />}
      {task === 'move' && <MoveDialog {...dialog} />}
      <ConfirmDialog
        open={task === 'reprocess'}
        onOpenChange={(o) => !o && setTask(null)}
        title={t('bulk.reprocessTitle', { count: own.length })}
        description={`${t('bulk.reprocessText', { count: paid })}${paid < own.length ? ` ${t('bulk.reprocessLocal', { count: own.length - paid })}` : ''}`}
        confirmLabel={t('bulk.reprocess')}
        danger={false}
        busy={bulk.busy}
        onConfirm={() => void bulk.reprocess(own)}
      />
      <ConfirmDialog
        open={task === 'destroy'}
        onOpenChange={(o) => !o && setTask(null)}
        title={t('bulk.destroyTitle', { count: own.length })}
        description={t('bulk.destroyText')}
        confirmLabel={t('bulk.destroy')}
        busy={bulk.busy}
        onConfirm={() => void bulk.destroy(own)}
      />
    </>
  )
}

function Action({ icon, label, ...rest }: { icon: ReactNode; label: string; disabled?: boolean; title?: string; onClick: () => void }) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      {...rest}
      className="inline-flex size-11 items-center justify-center gap-2 rounded-md text-sm font-semibold whitespace-nowrap transition-colors duration-150 hover:bg-hover active:bg-press disabled:opacity-40 md:h-10 md:w-auto md:px-3 [&_svg]:size-5 [&_svg]:text-ink-2 md:[&_svg]:size-[1.125rem]"
    >
      {icon}
      <span className="max-md:hidden">{label}</span>
    </button>
  )
}

type DialogProps = { onClose: () => void; docs: Document[]; own: Document[]; bulk: Bulk }

/** Says when only a part of the selection can be changed. */
function Partly({ own, docs }: Pick<DialogProps, 'own' | 'docs'>) {
  const { t } = useTranslation('archive')
  return own.length < docs.length ? <Banner className="mb-4">{t('bulk.partly', { count: own.length, total: docs.length })}</Banner> : null
}

function TagDialog({ onClose, docs, bulk }: DialogProps) {
  const { t } = useTranslation('archive')
  const { list } = useFormat()
  const tags = useQuery(queries.tags())
  const shares = useQuery(queries.shares())
  const owners = bulk.tagOwners(docs)
  const usable = (tags.data?.items ?? []).filter((x) => owners.has(x.tenantId))
  const [name, setName] = useState<string | null>(null)
  // Putting on such a tag shows the documents to other people, so it has to be said before.
  const sharedWith = (tag: string) => [...new Set((shares.data?.items ?? []).filter((s) => s.subject === 'tag' && s.subjectName.toLowerCase() === tag.toLowerCase() && owners.has(s.ownerTenantId)).map((s) => s.targetName))]
  const options: Option[] = mergeByName(usable).map((x) => ({ value: x.name, label: x.name, color: x.color, hint: sharedWith(x.name).length ? t('bulk.tagShares', { names: list(sharedWith(x.name)) }) : undefined })).sort((a, b) => a.label.localeCompare(b.label))
  const all = name && !options.some((o) => o.value === name) ? [{ value: name, label: name, hint: t('bulk.newTag') }, ...options] : options
  const names = name ? sharedWith(name) : []
  return (
    <Dialog
      open
      onOpenChange={onClose}
      title={t('bulk.tagTitle', { count: docs.length })}
      footer={<Button variant="primary" disabled={!name} busy={bulk.busy} onClick={() => name && void bulk.addTag(docs, name)}>{t('bulk.tagDo')}</Button>}
    >
      <PickList label={t('bulk.tagSearch')} options={all} loading={tags.isPending} selected={name ? [name] : []} onPick={setName} onCreate={setName} />
      {names.length > 0 && <Banner tone="warn" icon={<UsersIcon />} className="mt-3">{t('bulk.tagSharesText', { names: list(names) })}</Banner>}
    </Dialog>
  )
}

function UntagDialog({ onClose, docs, bulk }: DialogProps) {
  const { t } = useTranslation('archive')
  const [name, setName] = useState<string | null>(null)
  const used = new Map<string, Option & { count: number }>()
  for (const tag of docs.flatMap((d) => d.tags)) {
    const count = (used.get(tag.name)?.count ?? 0) + 1
    used.set(tag.name, { value: tag.name, label: tag.name, color: tag.color, count, hint: count })
  }
  return (
    <Dialog
      open
      onOpenChange={onClose}
      title={t('bulk.untagTitle')}
      footer={<Button variant="primary" disabled={!name} busy={bulk.busy} onClick={() => name && void bulk.removeTag(docs, name)}>{t('remove')}</Button>}
    >
      <PickList label={t('filter.tags')} options={[...used.values()]} selected={name ? [name] : []} onPick={setName} />
    </Dialog>
  )
}

function ShareDialog({ onClose, docs, own, bulk }: DialogProps) {
  const { t } = useTranslation('archive')
  const directory = useQuery(queries.directory())
  const [target, setTarget] = useState<string | null>(null)
  const [permission, setPermission] = useState<Share['permission']>('read')
  const owners = new Set(own.map((d) => d.tenantId))
  const targets = (directory.data?.tenants ?? []).filter((x) => !(owners.size === 1 && owners.has(x.id)))
  const chosen = targets.find((x) => x.id === target)
  const mails = own.some((d) => d.mime === MIME.mail)
  return (
    <Dialog
      open
      onOpenChange={onClose}
      title={t('bulk.shareTitle', { count: own.length })}
      footer={<Button variant="primary" disabled={!chosen} busy={bulk.busy} onClick={() => chosen && void bulk.share(own, chosen, permission)}>{t('share')}</Button>}
    >
      <Partly own={own} docs={docs} />
      <PickList label={t('bulk.shareWith')} loading={directory.isPending} options={targets.map((x) => ({ value: x.id, label: x.name, hint: x.managed ? t('domain:managed') : t(`domain:tenantKind.${x.kind}`) }))} selected={target ? [target] : []} onPick={setTarget} />
      <Segmented className="mt-4 flex w-full" label={t('bulk.permission')} value={permission} onChange={setPermission} options={(['read', 'edit'] as const).map((value) => ({ value, label: t(`domain:permission.${value}`) }))} />
      {mails && <Banner tone="warn" className="mt-3">{t(own.length === 1 ? 'domain:mailShared' : 'domain:mailsShared')}</Banner>}
    </Dialog>
  )
}

function MoveDialog({ onClose, docs, own, bulk }: DialogProps) {
  const { t } = useTranslation('archive')
  const [target, setTarget] = useState<string | null>(null)
  const [withMail, setWithMail] = useState(false)
  const from = new Set(own.map((d) => d.tenantId))
  const targets = useWritableTenants().filter((x) => !(from.size === 1 && from.has(x.id)))
  const chosen = targets.find((x) => x.id === target)
  const shared = own.filter((d) => d.access.sharedVia.length > 0).length
  return (
    <Dialog
      open
      onOpenChange={onClose}
      title={t('bulk.moveTitle', { count: own.length })}
      footer={<Button variant="primary" disabled={!chosen} busy={bulk.busy} onClick={() => chosen && void bulk.move(own, chosen, withMail)}>{t('bulk.move')}</Button>}
    >
      <Partly own={own} docs={docs} />
      <PickList label={t('bulk.moveTo')} options={targets.map((x) => ({ value: x.id, label: x.name, color: x.color }))} selected={target ? [target] : []} onPick={(id) => { setTarget(id); setWithMail(false) }} />
      {shared > 0 && <Banner tone="warn" className="mt-3">{t('bulk.moveEndsShares', { count: shared })}</Banner>}
      <MoveNotes docs={own} target={chosen ?? null} withMail={withMail} onWithMail={setWithMail} />
    </Dialog>
  )
}
