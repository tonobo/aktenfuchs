import { useId, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { api, type Document, type Fact } from '@/api'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { keys } from '@/api'
import { useUnsaved } from '@/app/unsaved'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Combobox, Field, Input, MultiCombobox, Select, Textarea, toastError, type Option } from '@/ui'
import { useEditDocument, useSetFacts, useVocabulary } from './actions'
import { TagChip, useCategoryName, useTagShares } from './index'
import { AMOUNT_KINDS, amountInput, amountKind, isUnsure, parseAmount, withFact } from './values'

/**
 * Editors for the values of a document. Each one saves by itself: text when the
 * field is left or Enter is pressed, a choice at once.
 */

/**
 * A text field with its own draft. Escape brings the saved value back. If saving fails,
 * the text stays in the field, says so, and is tried again when the field is left.
 * `since` is the value that was there when somebody began to type.
 */
export function DraftInput({ value, onSave, multiline, ...rest }: Omit<ComponentProps<'input'>, 'value' | 'onChange'> & { value: string; onSave: (value: string, failed: () => void, since: string) => void; multiline?: boolean }) {
  const [draft, setDraft] = useState<string | null>(null)
  const [failed, setFailed] = useState(false)
  const cancelled = useRef(false)
  const since = useRef<string | null>(null)
  const { t } = useTranslation('document')
  const errorId = useId()
  useUnsaved(draft !== null && draft !== value)
  const commit = () => {
    setFailed(false)
    if (draft !== null && draft !== value && !cancelled.current) {
      onSave(draft, () => {
        setDraft((typed) => typed ?? draft)
        setFailed(true)
      }, since.current ?? value)
    }
    // After a failure the next try goes against what is there by then.
    since.current = null
    cancelled.current = false
    setDraft(null)
  }
  const props = {
    ...rest,
    ...(failed ? { 'aria-invalid': true, 'aria-describedby': errorId } : {}),
    value: draft ?? value,
    onChange: (e: { target: { value: string } }) => {
      if (draft === null) since.current = value
      setDraft(e.target.value)
    },
    onBlur: commit,
    onKeyDown: (e: React.KeyboardEvent<HTMLElement>) => {
      if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
        e.preventDefault()
        e.currentTarget.blur()
      } else if (e.key === 'Escape') {
        cancelled.current = true
        e.currentTarget.blur()
      }
    },
  }
  // Long titles wrap instead of hiding their end.
  const control = multiline ? <Textarea {...(props as ComponentProps<'textarea'>)} rows={1} className={cn('min-h-11! resize-none py-2.5! md:min-h-10! md:py-2!', rest.className)} /> : <Input {...props} />
  return <>{control}{failed && <span id={errorId} role="alert" className="mt-1 block text-sm font-medium text-danger">{t('field.notSaved')}</span>}</>
}

export function TitleField({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('document')
  const edit = useEditDocument(doc)
  return (
    <Field label={t('field.title')} className={className}>
      <DraftInput multiline value={doc.title} enterKeyHint="done" data-field="title" onSave={(v, onError, since) => v.trim() && edit({ title: v.replace(/\s+/g, ' ').trim() }, { onError }, { title: since })} />
    </Field>
  )
}

export function DateField({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('document')
  const edit = useEditDocument(doc)
  return (
    <Field label={t('field.date')} className={className}>
      <DraftInput type="date" value={doc.docDate ?? ''} onSave={(v, onError, since) => edit({ docDate: v || null }, { onError }, { docDate: since || null })} />
    </Field>
  )
}

export function SenderField({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('document')
  const edit = useEditDocument(doc)
  const { senders } = useVocabulary(doc)
  const name = doc.correspondent?.name ?? null
  const names = [...new Set([...(name ? [name] : []), ...senders.map((c) => c.name)])].sort((a, b) => a.localeCompare(b))
  const save = (v: string | null, options?: { onError: () => void }, since = name) => v !== name && edit({ correspondentName: v }, options, { correspondentName: since })
  return (
    <Field label={t('field.sender')} className={className}>
      {doc.access.owner
        ? <Combobox placeholder={t('field.senderEmpty')} options={names.map((n) => ({ value: n, label: n }))} value={name} onChange={(v) => save(v)} onCreate={(v) => save(v)} />
        : <DraftInput placeholder={t('field.senderEmpty')} value={name ?? ''} onSave={(v, onError, since) => save(v.trim() || null, { onError }, since || null)} />}
    </Field>
  )
}

export function CategoryField({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('document')
  const edit = useEditDocument(doc)
  const nameOf = useCategoryName()
  const { categories } = useVocabulary(doc)
  const options: Option[] = categories.map((c) => ({ value: c.id, label: nameOf(c), color: c.color }))
  // The owner's category on a shared document is only a text until the user picks their own.
  const theirs = doc.category && !options.some((o) => o.value === doc.category?.id) ? nameOf(doc.category) : undefined
  return (
    <Field label={t('field.category')} className={className}>
      <Combobox placeholder={theirs ?? t('field.categoryEmpty')} options={options} value={doc.category?.id ?? null} onChange={(categoryId) => edit({ categoryId })} />
    </Field>
  )
}

/** Says what the amount is, so that offers and loans are not counted as spent. */
export function AmountKindField({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('domain')
  const setFacts = useSetFacts(doc)
  return (
    <Field label={t('fact.amount_kind')} className={className}>
      <Select value={amountKind(doc)} onChange={(e) => setFacts({ facts: withFact(doc.facts, 'amount_kind', 'text', e.target.value), was: doc.facts })}>
        {AMOUNT_KINDS.map((k) => <option key={k} value={k}>{t(`amountKind.${k}`)}</option>)}
      </Select>
    </Field>
  )
}

export function AmountField({ doc, className }: { doc: Document; className?: string }) {
  const { t, i18n } = useTranslation('document')
  const setFacts = useSetFacts(doc)
  const fact = doc.facts.find((f) => f.key === 'gross')
  const [invalid, setInvalid] = useState(false)
  // What was there when somebody began to type.
  const seen = useRef(doc.facts)
  const shown = fact ? amountInput(fact.value, i18n.language) : ''
  return (
    <Field label={t('field.amount')} className={className} error={invalid && t('field.amountInvalid')}>
      <span className="relative block">
        <DraftInput
          inputMode="decimal"
          className="num pr-13"
          value={shown}
          aria-label={t('field.amount')}
          aria-invalid={invalid || undefined}
          onFocus={() => {
            seen.current = doc.facts
            setInvalid(false)
          }}
          onSave={(v, onError) => {
            const amount = v.trim() ? parseAmount(v) : null
            if (v.trim() && !amount) return setInvalid(true)
            setFacts({ facts: withFact(seen.current, 'gross', 'money', amount, fact?.currency), was: seen.current }, { onError })
          }}
        />
        <span aria-hidden className="pointer-events-none absolute inset-y-0 right-3 grid place-items-center text-sm text-ink-2">{fact?.currency ?? 'EUR'}</span>
      </span>
    </Field>
  )
}

/**
 * Tags of a document. Suggested ones are dashed: "Passt" confirms them, the cross rejects them.
 * Tags of the owner on a shared document can be seen, but not changed.
 */
export function TagsField({ doc, className }: { doc: Document; className?: string }) {
  const { t } = useTranslation('document')
  const client = useQueryClient()
  const edit = useEditDocument(doc)
  const { tags, tenant } = useVocabulary(doc)
  const own = doc.tags.filter((x) => x.tenantId === tenant)
  const { list } = useFormat()
  const sharesWith = useTagShares(doc.suggestedTags.length > 0)
  const sharing = doc.suggestedTags.filter((x) => sharesWith(x).length > 0)
  const theirs = doc.tags.filter((x) => x.tenantId !== tenant)
  const options = [...new Map([...own, ...tags].map((x) => [x.id, x])).values()].map((x) => ({ value: x.id, label: x.name, color: x.color }))
  const ids = own.map((x) => x.id)
  const create = useMutation({
    mutationFn: (name: string) => api.tags.create({ tenantId: tenant, name }),
    onSuccess: (tag) => {
      client.setQueryData(keys.tags(tenant), (l: { items: unknown[] } | undefined) => l && { ...l, items: [...l.items, tag] })
      edit({ addTagIds: [tag.id] })
    },
    onError: toastError,
  })
  return (
    <Field label={t('field.tags')} className={className}>
      <MultiCombobox placeholder={t('field.tagsEmpty')} options={options} value={ids} onChange={(next) => edit({ addTagIds: next.filter((x) => !ids.includes(x)), removeTagIds: ids.filter((x) => !next.includes(x)) })} onCreate={(name) => create.mutate(name)} loading={create.isPending} />
      {doc.suggestedTags.length > 0 && (
        <ul className="flex flex-wrap items-center gap-2 pt-0.5" aria-label={t('field.suggestedTags')}>
          <li aria-hidden className="text-sm text-ink-2">{t('field.suggestedTags')}</li>
          {doc.suggestedTags.map((x) => (
            <li key={x.id} className="max-w-full">
              <TagChip tag={x} suggested onPick={() => edit({ addTagIds: [x.id] })} onRemove={() => edit({ removeTagIds: [x.id] })} />
            </li>
          ))}
        </ul>
      )}
      {sharing.length > 0 && <p className="text-sm text-ink-2">{t('field.tagShares', { count: sharing.length, tags: list(sharing.map((x) => x.name)), names: list([...new Set(sharing.flatMap(sharesWith))]) })}</p>}
      {theirs.length > 0 && (
        <p className="flex flex-wrap items-center gap-2 pt-0.5 text-sm text-ink-2">
          {t('field.theirTags', { name: doc.tenantName })}
          {theirs.map((x) => <TagChip key={x.id} tag={x} />)}
        </p>
      )}
    </Field>
  )
}

/** Asks for a look at a value that was recognised with little confidence. */
export function UnsureHint({ fact, children }: { fact: Fact | undefined; children?: ReactNode }) {
  const { t } = useTranslation('document')
  return fact && isUnsure(fact) ? <span className="text-xs font-semibold text-warn">{children ?? t('fact.unsure')}</span> : null
}
