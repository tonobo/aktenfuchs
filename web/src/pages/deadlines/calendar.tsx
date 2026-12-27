import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CalendarPlusIcon, CheckIcon, CopyIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, ApiError, keys, queries } from '@/api'
import { Banner, Button, ConfirmDialog, errorText, IconButton, Skeleton, toast, toastError } from '@/ui'

/** A value to take elsewhere: always selectable, and one tap copies it. */
export function CopyValue({ value, label, className }: { value: string; label: string; className?: string }) {
  const { t } = useTranslation('deadlines')
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
      setTimeout(() => setCopied(false), 1600)
    } catch {
      toast({ title: t('copy.failed'), tone: 'error' })
    }
  }
  return (
    <div className={className}>
      <div className="flex min-h-11 items-center gap-1 rounded-md border border-line bg-card pl-3">
        <span className="min-w-0 flex-1 py-2 text-sm font-medium break-all select-all">{value}</span>
        <IconButton label={t('copy.action', { label })} onClick={copy}>{copied ? <CheckIcon className="text-spruce" /> : <CopyIcon />}</IconButton>
      </div>
      <span role="status" className="sr-only">{copied ? t('copy.done') : ''}</span>
    </div>
  )
}

/** The personal calendar address: copy, open in the calendar app, replace. */
export function CalendarFeed() {
  const { t } = useTranslation('deadlines')
  const client = useQueryClient()
  const [asking, setAsking] = useState(false)
  const { data, error, isPending } = useQuery(queries.calendarToken())
  const renew = useMutation({
    mutationFn: api.calendarToken.renew,
    onSuccess: (token, _vars) => {
      client.setQueryData(keys.calendarToken(), token)
      setAsking(false)
      toast({ title: t(url ? 'calendar.renewed' : 'calendar.created'), tone: 'success' })
    },
    onError: toastError,
  })
  const enable = useMutation({
    mutationFn: api.calendarToken.enable,
    onSuccess: (token) => {
      client.setQueryData(keys.calendarToken(), token)
      toast({ title: t('calendar.enabled'), tone: 'success' })
    },
    onError: toastError,
  })
  const missing = error instanceof ApiError && error.code === 'not_found'
  const url = missing ? '' : (data?.url ?? '')

  if (isPending) return <Skeleton className="h-24" />
  if (error && !missing) return <Banner tone="danger">{errorText(error)}</Banner>
  if (!url)
    return <Button icon={<CalendarPlusIcon />} busy={renew.isPending} onClick={() => renew.mutate()} className="self-start">{t('calendar.create')}</Button>
  return (
    <div className="flex flex-col gap-3">
      {data?.off && <Banner tone="warn" action={<Button size="sm" busy={enable.isPending} onClick={() => enable.mutate()}>{t('calendar.enable')}</Button>}>{t('calendar.off')}</Banner>}
      <CopyValue value={url} label={t('calendar.address')} />
      <div className="flex flex-wrap gap-2">
        <Button asChild>
          <a href={url.replace(/^https?:/, 'webcal:')}><CalendarPlusIcon aria-hidden />{t('calendar.open')}</a>
        </Button>
        <Button variant="quiet" onClick={() => setAsking(true)}>{t('calendar.renew')}</Button>
      </div>
      <p className="text-sm text-ink-2">{t('calendar.secret')}</p>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title={t('calendar.renewTitle')}
        description={t('calendar.renewText')}
        confirmLabel={t('calendar.renew')}
        busy={renew.isPending}
        onConfirm={() => renew.mutate()}
      />
    </div>
  )
}
