import { useTranslation } from 'react-i18next'
import { Input } from '@/ui'

/** "2,50" and "2.50" are the same; empty is no limit; undefined is a mistake. */
export function parseCap(text: string): number | null | undefined {
  const s = text.trim().replace(',', '.')
  if (s === '') return null
  return /^\d{1,5}(\.\d{1,2})?$/.test(s) ? Number(s) : undefined
}
export const capText = (cap: number | null, decimal: string) => (cap === null ? '' : (Number.isInteger(cap) ? String(cap) : cap.toFixed(2)).replace('.', decimal))
export const useDecimal = () => (useTranslation().i18n.language?.startsWith('en') ? '.' : ',')

export const Amount = ({ value, onChange }: { value: string; onChange: (text: string) => void }) => <Input inputMode="decimal" autoComplete="off" maxLength={9} className="max-w-40" value={value} onChange={(e) => onChange(e.target.value)} />
