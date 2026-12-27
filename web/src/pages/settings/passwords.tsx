import { useQuery } from '@tanstack/react-query'
import { KeyRoundIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type PdfPassword } from '@/api'
import { useMe } from '@/app/session'
import { TenantLabel } from '@/components/document'
import { useFormat } from '@/lib/format'
import { Button, ConfirmDialog, Dialog, EmptyState, Field, IconButton, Input } from '@/ui'
import { PasswordInput } from './channels/form'
import { Area, canEdit, Loaded, OwnerSelect, refusal, Row, Rows, useAct } from './parts'

export function PasswordsArea() {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const { tenants } = useMe()
  const passwords = useQuery(queries.pdfPasswords())
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<PdfPassword | null>(null)
  const remove = useAct((p: PdfPassword) => api.pdfPasswords.remove(p.id), { refresh: [keys.pdfPasswords()], done: t('pdf.removed'), onDone: () => setRemoving(null) })
  const add = <Button variant="primary" icon={<PlusIcon />} onClick={() => setAdding(true)}>{t('pdf.add')}</Button>
  return (
    <Area title={t('area.passwords.title')} description={t('area.passwords.text')} action={passwords.data?.items.length ? add : undefined}>
      <Loaded query={passwords}>
        {({ items }) =>
          items.length ? (
            <Rows>
              {items.map((p) => {
                const owner = tenants.find((x) => x.id === p.tenantId)
                return (
                  <Row
                    key={p.id}
                    lead={<KeyRoundIcon aria-hidden className="size-5 shrink-0 text-ink-2" />}
                    title={p.label}
                    sub={<>{owner && <TenantLabel tenant={owner} />}<span className="block">{[t('pdf.since', { ago: fmt.ago(p.createdAt) }), p.sender && t('pdf.onlyFrom', { sender: p.sender })].filter(Boolean).join(' · ')}</span></>}
                    trail={owner && canEdit(owner) && <IconButton label={t('pdf.remove', { name: p.label })} onClick={() => setRemoving(p)}><Trash2Icon /></IconButton>}
                  />
                )
              })}
            </Rows>
          ) : (
            <EmptyState art={<KeyRoundIcon />} title={t('pdf.none')} action={add}>{t('pdf.noneText')}</EmptyState>
          )
        }
      </Loaded>
      {adding && <AddDialog onClose={() => setAdding(false)} />}
      <ConfirmDialog open={removing !== null} onOpenChange={(open) => !open && setRemoving(null)} title={t('pdf.removeTitle', { name: removing?.label ?? '' })} description={t('pdf.removeText')} confirmLabel={t('delete')} busy={remove.isPending} onConfirm={() => removing && remove.mutate(removing)} />
    </Area>
  )
}

function AddDialog({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation('settings')
  const { tenants, user } = useMe()
  const id = useId()
  const [tenantId, setTenantId] = useState(user.personalTenantId)
  const [label, setLabel] = useState('')
  const [password, setPassword] = useState('')
  const [sender, setSender] = useState('')
  const [tried, setTried] = useState(false)
  const add = useAct(() => api.pdfPasswords.create({ tenantId, label: label.trim(), password, sender: sender.trim() || undefined }), { refresh: [keys.pdfPasswords()], done: t('pdf.added'), onDone: onClose, fields: ['sender'] })
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('pdf.add')} description={t('pdf.addText')} footer={<Button type="submit" form={id} variant="primary" busy={add.isPending}>{t('save')}</Button>}>
      <form
        id={id}
        noValidate
        className="flex flex-col gap-5"
        onSubmit={(e) => {
          e.preventDefault()
          setTried(true)
          if (label.trim() && password && !add.isPending) add.mutate()
        }}
      >
        <OwnerSelect label={t('pdf.owner')} tenants={tenants.filter((x) => x.kind !== 'virtual' && canEdit(x))} value={tenantId} onChange={setTenantId} />
        <Field label={t('pdf.label')} error={tried && !label.trim() ? t('nameMissing') : undefined}><Input value={label} maxLength={100} placeholder={t('pdf.labelExample')} onChange={(e) => setLabel(e.target.value)} /></Field>
        <Field label={t('pdf.password')} error={tried && !password ? t('pdf.passwordMissing') : undefined}><PasswordInput value={password} onChange={(e) => setPassword(e.target.value)} /></Field>
        <Field label={t('pdf.sender')} hint={t('pdf.senderHint')} error={refusal(add.error, 'sender') ? t('pdf.senderInvalid') : undefined}><Input value={sender} maxLength={250} inputMode="email" autoComplete="off" placeholder={t('pdf.senderExample')} onChange={(e) => setSender(e.target.value)} /></Field>
      </form>
    </Dialog>
  )
}
