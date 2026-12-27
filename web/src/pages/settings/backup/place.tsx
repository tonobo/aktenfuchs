import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, type BackupTarget } from '@/api'
import { Banner, Button, Checkbox, Field, Input } from '@/ui'
import { PasswordInput } from '../channels/form'
import { refusal } from '../parts'
import { useRefresh, useSecretRequest } from './parts'

export const CLEANUP_DAYS = 30
const FIELDS = ['place', 'accessKeyId', 'secretAccessKey', 'cleanupDays', 'name'] as const

/** What people copy from the page of their provider: often without https, sometimes with a slash at the end. */
export function tidyAddress(typed: string): string {
  const s = typed.trim().replace(/\/+$/, '')
  return !s || /^https?:\/\//i.test(s) ? s : `https://${s}`
}
/** Many addresses name the region. */
export const regionOf = (address: string) => /^https:\/\/(?:s3[.-])?([a-z]{2,}(?:-[a-z]+)*-?\d+)\./i.exec(address)?.[1]?.toLowerCase() ?? ''

function isAddress(s: string) {
  try {
    const u = new URL(s)
    return u.protocol === 'https:' && u.pathname === '/' && !u.search && !u.username
  } catch {
    return false
  }
}

/** Address and access key of a bucket. The server tests both and stores them only if it can write there. */
export function PlaceForm({ onDone, onCancel }: { onDone: (t: BackupTarget) => void; onCancel?: () => void }) {
  const { t } = useTranslation('backup')
  const refresh = useRefresh()
  const { busy, error, run } = useSecretRequest(FIELDS)
  const [endpoint, setEndpoint] = useState('')
  const [region, setRegion] = useState('')
  const [bucket, setBucket] = useState('')
  const [virtualHost, setVirtualHost] = useState(false)
  const [accessKeyId, setAccessKeyId] = useState('')
  const [secretAccessKey, setSecret] = useState('')
  const [cleanup, setCleanup] = useState(true)
  const [tried, setTried] = useState(false)
  const address = tidyAddress(endpoint)
  const place = refusal(error, 'place')
  const access = refusal(error, 'accessKeyId') ?? refusal(error, 'secretAccessKey')
  const rule = refusal(error, 'cleanupDays')
  const why = (reason: string) => t([`refused.${reason}`, 'refused.invalid'])
  const missing = (value: string) => (tried && !value.trim() ? t('place.missing') : undefined)
  const errors = {
    endpoint: tried && !isAddress(address) ? t('place.badAddress') : place && !['wrong_region', 'no_bucket'].includes(place) ? why(place) : undefined,
    region: missing(region) ?? (place === 'wrong_region' ? why(place) : undefined),
    bucket: missing(bucket) ?? (place === 'no_bucket' ? why(place) : undefined),
    accessKeyId: missing(accessKeyId) ?? (access ? why(access) : undefined),
    secretAccessKey: missing(secretAccessKey),
  }
  const submit = () => {
    setTried(true)
    if (!isAddress(address) || ![region, bucket, accessKeyId, secretAccessKey].every((x) => x.trim())) return
    void run(async () => {
      const made = await api.backup.addTarget({
        name: bucket.trim(), place: { endpoint: address, region: region.trim(), bucket: bucket.trim(), virtualHost },
        accessKeyId: accessKeyId.trim(), secretAccessKey: secretAccessKey.trim(), ...(cleanup ? { cleanupDays: CLEANUP_DAYS } : {}),
      })
      setSecret('')
      await refresh()
      onDone(made)
    })
  }
  return (
    <form noValidate className="flex max-w-xl flex-col gap-5" onSubmit={(e) => { e.preventDefault(); submit() }}>
      <Field label={t('place.endpoint')} hint={t('place.endpointHint')} error={errors.endpoint}>
        <Input value={endpoint} inputMode="url" autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder={t('place.endpointExample')} onChange={(e) => setEndpoint(e.target.value)}
          onBlur={() => { setEndpoint(address); if (!region) setRegion(regionOf(address)) }} />
      </Field>
      <div className="grid gap-5 sm:grid-cols-2">
        <Field label={t('place.bucket')} error={errors.bucket}><Input value={bucket} autoComplete="off" autoCapitalize="none" spellCheck={false} onChange={(e) => setBucket(e.target.value)} /></Field>
        <Field label={t('place.region')} hint={t('place.regionHint')} error={errors.region}><Input value={region} autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder={t('place.regionExample')} onChange={(e) => setRegion(e.target.value)} /></Field>
      </div>
      <Field label={t('place.accessKeyId')} error={errors.accessKeyId}><Input value={accessKeyId} autoComplete="off" autoCapitalize="none" spellCheck={false} onChange={(e) => setAccessKeyId(e.target.value)} /></Field>
      <Field label={t('place.secretAccessKey')} hint={t('place.secretHint')} error={errors.secretAccessKey}><PasswordInput value={secretAccessKey} onChange={(e) => setSecret(e.target.value)} /></Field>
      <div>
        <Checkbox label={t('place.cleanup', { count: CLEANUP_DAYS })} hint={t('place.cleanupHint')} checked={cleanup} onCheckedChange={setCleanup} />
        <Checkbox label={t('place.virtualHost')} hint={t('place.virtualHostHint')} checked={virtualHost} onCheckedChange={setVirtualHost} />
      </div>
      {rule && <div role="alert"><Banner tone="warn" title={t('place.ruleFailed')}>{t(rule === 'foreign_rules' ? 'refused.foreign_rules' : 'place.ruleDenied')} {t('place.withoutRule')}</Banner></div>}
      <div className="flex flex-col gap-2 sm:flex-row">
        <Button type="submit" variant="primary" busy={busy}>{t('place.test')}</Button>
        {onCancel && !busy && <Button variant="quiet" onClick={onCancel}>{t('back')}</Button>}
      </div>
      <p role="status" className="-mt-2 text-sm text-ink-2">{busy ? t('place.testing') : ''}</p>
    </form>
  )
}
