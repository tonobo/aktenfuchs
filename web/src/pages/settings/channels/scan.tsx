import { ScanLineIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api, ApiError, keys, type Channel } from '@/api'
import { useMe } from '@/app/session'
import { Banner, Button, Dialog, Segmented, Switch, toast, toastError } from '@/ui'

/** The device says itself what is missing, such as paper. */
const refused = (err: unknown) => (err instanceof ApiError && err.code === 'conflict' ? err.message : null)

/** Starts a scan on a network printer. */
export function ScanButton({ channel, variant, size }: { channel: Channel; variant?: 'primary' | 'secondary'; size?: 'sm' | 'md' }) {
  const { t } = useTranslation('settings')
  const { features } = useMe()
  const [open, setOpen] = useState(false)
  const [source, setSource] = useState<'platen' | 'adf'>('platen')
  const [color, setColor] = useState(true)
  const [duplex, setDuplex] = useState(false)
  const client = useQueryClient()
  const scan = useMutation({
    mutationFn: () => api.channels.scan(channel.id, { source, color, duplex: source === 'adf' && duplex }),
    onSuccess: () => {
      toast({ title: t('scan.started'), tone: 'success' })
      setOpen(false)
    },
    onError: (err) => { if (!refused(err)) toastError(err) },
    onSettled: () => client.invalidateQueries({ queryKey: keys.channels() }),
  })
  const reason = refused(scan.error)
  if (!features.scan || !channel.enabled) return null
  return (
    <>
      <Button variant={variant} size={size} icon={<ScanLineIcon />} onClick={() => { scan.reset(); setOpen(true) }}>{t('scan.now')}</Button>
      <Dialog
        size="sm"
        open={open}
        onOpenChange={setOpen}
        title={t('scan.now')}
        description={t('scan.text', { name: channel.name })}
        footer={<Button variant="primary" icon={<ScanLineIcon />} busy={scan.isPending} onClick={() => scan.mutate()}>{t('scan.start')}</Button>}
      >
        <div className="flex flex-col gap-4">
          {reason && <Banner tone="danger" title={t('scan.refused')}>{t('problem.detail', { detail: reason })}</Banner>}
          <Segmented className="flex" label={t('scan.source')} value={source} onChange={setSource} options={[{ value: 'platen', label: t('scan.platen') }, { value: 'adf', label: t('scan.adf') }]} />
          <Switch label={t('scan.color')} checked={color} onCheckedChange={setColor} />
          {source === 'adf' && <Switch label={t('scan.duplex')} checked={duplex} onCheckedChange={setDuplex} />}
        </div>
      </Dialog>
    </>
  )
}
