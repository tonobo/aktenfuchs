import { CopyIcon, PlusIcon, XIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError, queries, type DocumentDetail, type Fact, type FactInput } from '@/api'
import { useUnsaved } from '@/app/unsaved'
import { useSetFacts } from '@/components/document/actions'
import { AmountKindField, UnsureHint } from '@/components/document/fields'
import { amountInput, amountKind, hasAmount, parseAmount } from '@/components/document/values'
import { cn } from '@/lib/cn'
import { useFormat } from '@/lib/format'
import { Button, Combobox, Field, IconButton, Input, Section, toast, toastUndo } from '@/ui'

const TYPES: Record<string, Fact['type']> = {
  gross: 'money', net: 'money', tax: 'money', due_date: 'date', invoice_number: 'text', customer_number: 'text', iban: 'iban',
  recipient: 'text', cancel_by: 'date', contract_end: 'date', notice_period_days: 'number', warranty_until: 'date',
}
const ORDER = Object.keys(TYPES)
const COPY = new Set(['iban', 'invoice_number', 'customer_number'])

export function useFactLabel() {
  const { t, i18n } = useTranslation('domain')
  // A field people made up themselves keeps the name they gave it.
  return (key: string) => (i18n.exists(`domain:fact.${key}`) ? t(`fact.${key}`) : key)
}

export function FactsSection({ doc }: { doc: DocumentDetail }) {
  const { t } = useTranslation('document')
  const [editing, setEditing] = useState(false)
  const { t: domain } = useTranslation('domain')
  // What the amount counts as has its own field, which is there all the time.
  const facts = doc.facts.filter((f) => f.key !== 'amount_kind').sort((a, b) => rank(a.key) - rank(b.key))
  if (!facts.length && !doc.access.canEdit) return null
  return (
    <Section title={t('facts.title')} action={!editing && doc.access.canEdit && <Button size="sm" variant="quiet" className="-mt-1 -mr-3" icon={facts.length ? undefined : <PlusIcon />} onClick={() => setEditing(true)}>{facts.length ? t('edit') : t('add')}</Button>}>
      {editing ? <FactsForm doc={doc} facts={facts} onDone={() => setEditing(false)} />
        : facts.length ? <dl className="-mt-1 divide-y divide-line">{facts.map((f) => <FactRow key={f.id} fact={f} />)}</dl>
          : <p className="text-sm text-ink-2">{t('facts.none')}</p>}
      {!editing && hasAmount(doc) && (doc.access.canEdit ? <AmountKindField doc={doc} className="mt-3" />
        : amountKind(doc) !== 'cost' && <p className="mt-3 text-sm text-ink-2">{domain('fact.amount_kind')}: {domain(`amountKind.${amountKind(doc)}`)}</p>)}
    </Section>
  )
}
const rank = (key: string) => (ORDER.includes(key) ? ORDER.indexOf(key) : ORDER.length)

function FactRow({ fact }: { fact: Fact }) {
  const { t } = useTranslation('document')
  const label = useFactLabel()(fact.key)
  const format = useFormat()
  const value = fact.type === 'money' ? format.money(fact.value, fact.currency) : fact.type === 'date' ? format.date(fact.value) : fact.type === 'iban' ? format.iban(fact.value) : fact.value
  const copy = () => navigator.clipboard.writeText(fact.value).then(() => toast({ title: t('facts.copied', { label }), tone: 'success' }), () => toast({ title: t('facts.copyFailed'), tone: 'error' }))
  return (
    <div className="flex min-h-11 items-center gap-3 py-2 text-sm">
      <dt className="w-[38%] shrink-0 text-ink-2">{label}</dt>
      <dd className="min-w-0 flex-1" title={t(`domain:factSource.${fact.source}`)}>
        <span className="num font-semibold">{value}</span>
        <span className="block empty:hidden"><UnsureHint fact={fact} /></span>
      </dd>
      {COPY.has(fact.key) && <IconButton size="sm" label={t('facts.copy', { label })} onClick={() => void copy()}><CopyIcon /></IconButton>}
    </div>
  )
}

type Draft = { id: number; key: string; type: Fact['type']; text: string; currency?: string; before?: Fact }

const toDraft = (f: Fact, id: number, lang: string): Draft => ({ id, key: f.key, type: f.type, currency: f.currency, before: f, text: f.type === 'money' ? amountInput(f.value, lang) : f.value })

/** Changed together, because amounts and dates of one document belong together. */
function FactsForm({ doc, facts, onDone }: { doc: DocumentDetail; facts: Fact[]; onDone: () => void }) {
  const { t, i18n } = useTranslation('document')
  const label = useFactLabel()
  const save = useSetFacts(doc)
  const client = useQueryClient()
  const format = useFormat()
  const [rows, setRows] = useState<Draft[]>(() => facts.map((f, id) => toDraft(f, id, i18n.language)))
  const [errors, setErrors] = useState<Set<number>>(new Set())
  const [busy, setBusy] = useState(false)
  const [serial, setSerial] = useState(facts.length)
  const [opened] = useState(rows)
  // What this form knows of. Only the difference to it is saved.
  const [seen, setSeen] = useState<Fact[]>(facts)
  const [changed, setChanged] = useState<string[]>([])
  useUnsaved(rows !== opened)
  const change = (id: number, text: string) => {
    setRows((r) => r.map((x) => (x.id === id ? { ...x, text } : x)))
    setErrors((e) => new Set([...e].filter((x) => x !== id)))
  }
  const add = (key: string) => {
    const name = key.trim()
    if (!name || rows.some((r) => r.key === name)) return
    setRows((r) => [...r, { id: serial, key: name, type: TYPES[name] ?? 'text', text: '', currency: TYPES[name] === 'money' ? 'EUR' : undefined }])
    setSerial((n) => n + 1)
  }
  /** Shows what somebody else has entered in the meantime. Saving again is then a decision. */
  const showOther = async (keys: string[]) => {
    const now = await client.fetchQuery({ ...queries.document(doc.id), staleTime: 0 }).catch(() => null)
    if (!now) return
    const theirs = now.facts.filter((f) => keys.includes(f.key))
    setSeen((s) => [...s.filter((f) => !keys.includes(f.key)), ...theirs])
    setChanged(keys)
    // What this form has removed comes back with the new value.
    setRows((r) => [...r, ...theirs.filter((f) => !r.some((x) => x.key === f.key)).map((f, i) => toDraft(f, serial + i, i18n.language))])
    setSerial((n) => n + theirs.length)
  }
  const submit = () => {
    const wrong = new Set<number>()
    const next = rows.flatMap((r): FactInput[] => {
      if (!r.text.trim()) return []
      const value = readValue(r)
      if (value === null) wrong.add(r.id)
      return value === null ? [] : [{ key: r.key, type: r.type, value, ...(r.currency ? { currency: r.currency } : {}) }]
    })
    if (wrong.size) return setErrors(wrong)
    setBusy(true)
    save({ facts: next, was: seen }, {
      // Until then everything stays in the form, so a lost connection costs nothing.
      onSuccess: () => {
        toastUndo(t('facts.saved'), () => save({ facts: seen, was: next }))
        onDone()
      },
      onError: (err) => {
        if (err instanceof ApiError && err.code === 'conflict') void showOther(Object.keys(err.fields))
      },
      onSettled: () => setBusy(false),
    })
  }
  const theirs = (r: Draft) => {
    const f = seen.find((x) => x.key === r.key)
    return f && t('facts.changed', { value: f.type === 'money' ? format.money(f.value, f.currency) : f.type === 'date' ? format.date(f.value) : f.type === 'iban' ? format.iban(f.value) : f.value })
  }
  const free = ORDER.filter((k) => !rows.some((r) => r.key === k)).map((k) => ({ value: k, label: label(k) }))
  return (
    <form noValidate className="flex flex-col gap-3.5" onSubmit={(e) => { e.preventDefault(); submit() }}>
      {rows.map((r) => (
        <div key={r.id} className={cn('flex gap-1', changed.includes(r.key) ? 'items-center' : 'items-end')}>
          <Field label={label(r.key)} hint={changed.includes(r.key) && theirs(r)} error={errors.has(r.id) && t(r.type === 'money' ? 'field.amountInvalid' : r.type === 'iban' ? 'facts.ibanInvalid' : 'facts.numberInvalid')} className="min-w-0 flex-1">
            <Input
              type={r.type === 'date' ? 'date' : 'text'}
              inputMode={r.type === 'money' ? 'decimal' : r.type === 'number' ? 'numeric' : undefined}
              autoFocus={!r.before}
              value={r.text}
              onChange={(e) => change(r.id, e.target.value)}
            />
          </Field>
          <IconButton label={t('facts.remove', { label: label(r.key) })} onClick={() => setRows((x) => x.filter((y) => y.id !== r.id))}><XIcon /></IconButton>
        </div>
      ))}
      <Field label={t('facts.add')} hint={t('facts.addHint')}>
        <Combobox key={serial} placeholder={t('facts.addPlaceholder')} options={free} value={null} onChange={(k) => k && add(k)} onCreate={add} />
      </Field>
      <div className="flex justify-end gap-2">
        <Button variant="quiet" onClick={onDone}>{t('cancel')}</Button>
        <Button type="submit" busy={busy}>{t('save')}</Button>
      </div>
    </form>
  )
}

function readValue({ type, text }: Draft): string | null {
  const s = text.trim()
  if (type === 'money') return parseAmount(s)
  if (type === 'number') return /^-?\d+([.,]\d+)?$/.test(s) ? s.replace(',', '.') : null
  if (type === 'iban') return /^[A-Z]{2}\d{2}[A-Z0-9]{10,30}$/.test(s.replace(/\s/g, '').toUpperCase()) ? s.replace(/\s/g, '').toUpperCase() : null
  return s
}
