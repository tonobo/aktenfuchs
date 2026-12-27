import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { DocumentDetail } from '@/api'
import { useFormat } from '@/lib/format'
import { ConfirmDialog } from '@/ui'
import { MoveNotes } from './move-notes'

type Target = { id: string; name: string }

/** Moving acts at once, and sharing does not come back with it, so it is asked for. With `offer` the other side has to accept. */
export function MoveConfirm({ doc, target, offer, onClose, onMove }: { doc: DocumentDetail; target: Target | null; offer?: boolean; onClose: () => void; onMove: (target: Target & { withMail: boolean }) => void }) {
  const { t } = useTranslation('document')
  const { list } = useFormat()
  // Only for the target it was ticked for, and only until the question is closed.
  const [mailTo, setMailTo] = useState<string | null>(null)
  const withMail = target !== null && mailTo === target.id
  const close = () => {
    setMailTo(null)
    onClose()
  }
  const names = [...new Set(doc.access.sharedVia.map((s) => s.targetName))]
  const name = target?.name ?? ''
  return (
    <ConfirmDialog
      open={target !== null}
      onOpenChange={(open) => !open && close()}
      danger={!offer && names.length > 0}
      title={t(offer ? 'give.offerAsk' : 'give.moveAsk', { name })}
      description={offer ? t('give.offerMeans', { name }) : names.length ? t('give.moveEnds', { name, names: list(names) }) : t('give.moveNoShares', { name })}
      confirmLabel={t(offer ? 'give.offer' : 'give.move')}
      onConfirm={() => {
        if (target) onMove({ ...target, withMail })
        close()
      }}
    >
      <MoveNotes docs={[doc]} target={target} withMail={withMail} onWithMail={(on) => setMailTo(on && target ? target.id : null)} />
    </ConfirmDialog>
  )
}
