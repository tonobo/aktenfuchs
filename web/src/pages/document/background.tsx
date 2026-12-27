import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { getRouteApi, Link } from '@tanstack/react-router'
import { ExternalLinkIcon, FileTextIcon, LandmarkIcon, MailIcon, XIcon } from 'lucide-react'
import { useDeferredValue, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type DocumentDetail, type Link as DocLink, type LinkInput } from '@/api'
import { downloadsOf } from '@/components/document/downloads'
import { safeUrl } from '@/components/document/values'
import { useFormat } from '@/lib/format'
import { Button, Field, IconButton, Input, Segmented, Tabs, toastError, toastUndo } from '@/ui'

const route = getRouteApi('/app/documents/$documentId')
type Tab = 'links' | 'origin' | 'history'

export function BackgroundTabs({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  const { tab } = route.useSearch()
  const navigate = route.useNavigate()
  const value: Tab = tab === 'origin' || tab === 'history' ? tab : 'links'
  return (
    <Tabs<Tab>
      label={t('tabs.label')}
      value={value}
      onChange={(next) => void navigate({ search: (s) => ({ ...s, tab: next }), replace: true, resetScroll: false })}
      items={[
        { value: 'links', label: t('tabs.links'), count: doc.links.length, content: <Links doc={doc} /> },
        { value: 'origin', label: t('tabs.origin'), content: <Origin doc={doc} /> },
        { value: 'history', label: t('tabs.history'), content: <History doc={doc} /> },
      ]}
    />
  )
}

// ----- links -----

const linkIcons = { document: FileTextIcon, url: ExternalLinkIcon, firefly: LandmarkIcon, mail: MailIcon }

function Links({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const [adding, setAdding] = useState(false)
  const settle = () => void client.invalidateQueries({ queryKey: keys.document(doc.id) })
  const add = useMutation({ mutationFn: (l: LinkInput) => api.documents.addLink(doc.id, l), onSuccess: () => setAdding(false), onError: toastError, onSettled: settle })
  const remove = useMutation({
    mutationFn: (l: DocLink) => api.documents.removeLink(doc.id, l.id),
    onSuccess: (_, { kind, targetId, url, title }) => toastUndo(t('links.removed'), () => add.mutate({ kind, title, ...(targetId ? { targetId } : {}), ...(url ? { url } : {}) })),
    onError: toastError,
    onSettled: settle,
  })
  return (
    <div className="flex flex-col gap-3">
      {doc.links.length > 0 && (
        <ul className="divide-y divide-line">
          {doc.links.map((l) => {
            const Icon = linkIcons[l.kind] ?? ExternalLinkIcon
            const href = safeUrl(l.url)
            const cls = 'min-w-0 flex-1 py-2.5 text-sm font-semibold hover:underline'
            return (
              <li key={l.id} className="flex min-h-11 items-center gap-3">
                <Icon aria-hidden className="size-4.5 shrink-0 text-ink-2" />
                {l.kind === 'document' && l.targetId ? <Link to="/documents/$documentId" params={{ documentId: l.targetId }} className={cls}>{l.title}</Link>
                  : href ? <a href={href} target="_blank" rel="noreferrer noopener" className={cls}>{l.title}<span className="block truncate text-xs font-normal text-ink-2">{href}</span></a>
                    : <span className="min-w-0 flex-1 py-2.5 text-sm">{l.title}</span>}
                {doc.access.canEdit && <IconButton size="sm" label={t('links.remove', { title: l.title })} onClick={() => remove.mutate(l)}><XIcon /></IconButton>}
              </li>
            )
          })}
        </ul>
      )}
      {!doc.links.length && !adding && <p className="text-sm text-ink-2">{t('links.none')}</p>}
      {doc.access.canEdit && (adding ? <LinkForm doc={doc} busy={add.isPending} onCancel={() => setAdding(false)} onAdd={(l) => add.mutate(l)} />
        : <div><Button size="sm" onClick={() => setAdding(true)}>{t('links.add')}</Button></div>)}
    </div>
  )
}

function LinkForm({ doc, busy, onCancel, onAdd }: { doc: DocumentDetail; busy: boolean; onCancel: () => void; onAdd: (l: LinkInput) => void }) {
  const { t } = useTranslation('document')
  const [kind, setKind] = useState<'document' | 'url'>('document')
  const [url, setUrl] = useState('')
  const [title, setTitle] = useState('')
  const [wrong, setWrong] = useState(false)
  return (
    <form
      noValidate
      className="flex flex-col gap-3.5"
      onSubmit={(e) => {
        e.preventDefault()
        const href = safeUrl(/^[a-z]+:/i.test(url) ? url : `https://${url}`)
        if (!url.trim() || !href) return setWrong(true)
        onAdd({ kind: 'url', url: href, title: title.trim() || new URL(href).hostname || href })
      }}
    >
      <Segmented label={t('links.kind')} value={kind} onChange={setKind} options={[{ value: 'document', label: t('links.document') }, { value: 'url', label: t('links.url') }]} />
      {kind === 'document' ? <DocumentPicker label={t('links.which')} exclude={[doc.id, ...doc.links.flatMap((l) => l.targetId ?? [])]} onPick={(d) => onAdd({ kind: 'document', targetId: d.id })} /> : (
        <>
          <Field label={t('links.address')} error={wrong && t('links.addressInvalid')}><Input type="url" autoFocus placeholder={'https://'} value={url} onChange={(e) => { setUrl(e.target.value); setWrong(false) }} /></Field>
          <Field label={t('links.name')}><Input value={title} onChange={(e) => setTitle(e.target.value)} /></Field>
        </>
      )}
      <div className="flex justify-end gap-2">
        <Button variant="quiet" onClick={onCancel}>{t('cancel')}</Button>
        {kind === 'url' && <Button type="submit" busy={busy}>{t('add')}</Button>}
      </div>
    </form>
  )
}

/** Finds a document by typing. Results come from the quick search, so only visible ones appear. */
export function DocumentPicker({ label, exclude, onPick }: { label: string; exclude: string[]; onPick: (d: { id: string; title: string }) => void }) {
  const { t } = useTranslation('document')
  const [text, setText] = useState('')
  const q = useDeferredValue(text)
  const { data, isFetching } = useQuery(queries.quickSearch(q))
  const format = useFormat()
  const found = (q.trim().length > 1 ? (data?.documents ?? []) : []).filter((d) => !exclude.includes(d.id))
  return (
    <div>
      <Field label={label} hint={q.trim().length > 1 && !isFetching && !found.length ? t('noMatches') : t('links.typeToFind')}>
        <Input type="search" autoFocus value={text} onChange={(e) => setText(e.target.value)} />
      </Field>
      {found.length > 0 && (
        <ul className="mt-2 divide-y divide-line">
          {found.map((d) => (
            <li key={d.id}>
              <button type="button" onClick={() => onPick(d)} className="flex min-h-11 w-full flex-col justify-center rounded-sm px-2 py-1.5 text-left text-sm hover:bg-hover">
                <span className="font-semibold">{d.title}</span>
                <span className="text-ink-2">{[d.correspondent?.name, d.docDate && format.date(d.docDate)].filter(Boolean).join(' · ')}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

// ----- origin -----

function Origin({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  const format = useFormat()
  const { source } = doc
  const original = doc.files.find((f) => f.role === 'original')
  const rows: [string, ReactNode][] = [
    [t('origin.via'), [t(`domain:source.${source.kind}`), source.channelName].filter(Boolean).join(' · ')],
    [t('origin.from'), source.from],
    [t('origin.subject'), source.subject],
    [t('origin.added'), format.dateTime(doc.addedAt)],
    [t('origin.file'), original?.filename],
    [t('origin.size'), format.bytes(original?.size ?? doc.size)],
    ...doc.history.filter((h) => h.action === 'origin_added').map((h): [string, ReactNode] => [t('origin.again'), format.dateTime(h.at)]),
  ]
  return (
    <div className="flex flex-col gap-4">
      <dl className="-mt-2 divide-y divide-line text-sm">
        {rows.filter(([, v]) => v !== undefined && v !== '').map(([k, v], i) => (
          <div key={i} className="flex gap-3 py-2.5"><dt className="w-[38%] shrink-0 text-ink-2">{k}</dt><dd className="min-w-0 flex-1 font-medium">{v}</dd></div>
        ))}
      </dl>
      <div className="flex flex-wrap items-center gap-2">
        {downloadsOf(doc).map((f) => <Button key={f.kind} size="sm" asChild><a href={f.href} download>{f.icon}{t(f.label)}</a></Button>)}
        <p className="text-sm text-ink-2">{t('origin.kept')}</p>
      </div>
    </div>
  )
}

// ----- history -----

const FIELDS = new Set(['title', 'docDate', 'correspondentName', 'categoryId', 'tagIds', 'suggestedTagIds', 'aiPolicy', 'lang'])

const OTHERS = { title: 'title', date: 'docDate', correspondent: 'correspondentName', category: 'categoryId' } as const

function History({ doc }: { doc: DocumentDetail }) {
  const { t, i18n } = useTranslation('document')
  const format = useFormat()
  const line = ({ action, detail }: DocumentDetail['history'][number]) => {
    const key = i18n.exists(`document:history.${action}`) ? action : 'updated'
    const text = (name: string) => (typeof detail[name] === 'string' ? detail[name] : '')
    const fields = Array.isArray(detail.fields) ? detail.fields.filter((f): f is string => typeof f === 'string' && FIELDS.has(f)).map((f) => t(`history.field.${f}`)) : []
    // What the parts of a stack disagreed about, and what is left out of the whole.
    const others = Array.isArray(detail.others) ? (detail.others as { field: string; value: string }[]).map(({ field, value }) => {
      const name = field in OTHERS ? t(`history.field.${OTHERS[field as keyof typeof OTHERS]}`) : i18n.exists(`domain:fact.${field}`) ? t(`domain:fact.${field}`) : field
      return t('history.other', { name, value: field === 'date' ? format.date(value) : value })
    }) : []
    if (others.length) return `${t(`history.${key}`)}. ${t('history.others', { others: format.list(others) })}`
    if (key === 'updated' && fields.length) return t('history.updatedFields', { fields: format.list([...new Set(fields)]) })
    const name = text('to') || text('with') || text('name')
    return name && i18n.exists(`document:history.${key}To`) ? t(`history.${key}To`, { name }) : t(`history.${key}`)
  }
  return (
    <ol className="-mt-1 flex flex-col">
      {doc.history.map((h, i) => (
        <li key={i} className="relative flex gap-3 pb-4 text-sm last:pb-0">
          <span aria-hidden className="mt-1.5 size-2 shrink-0 rounded-full bg-line-strong" />
          {i < doc.history.length - 1 && <span aria-hidden className="absolute top-4 bottom-0 left-[3.5px] w-px bg-line" />}
          <span className="min-w-0">
            <span className="block font-medium">{line(h)}</span>
            <span className="text-ink-2">{h.actor} · <time dateTime={h.at} title={format.dateTime(h.at)}>{format.ago(h.at)}</time></span>
          </span>
        </li>
      ))}
    </ol>
  )
}
