import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

/** `YYYY-MM-DD` is a calendar day, not an instant: noon local time keeps it on that day everywhere. */
export const parseDay = (day: string) => new Date(`${day.slice(0, 10)}T12:00:00`)
/** Today as `YYYY-MM-DD` in local time, moved by `offset` days. */
export function localDay(offset = 0, from = new Date()): string {
  const d = new Date(from.getFullYear(), from.getMonth(), from.getDate() + offset, 12)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}
/** Whole days from today to a date, negative for the past. */
export const daysUntil = (day: string, today = localDay()) => Math.round((parseDay(day).getTime() - parseDay(today).getTime()) / 86_400_000)

export const isPast = (instant: string) => Date.parse(instant) <= Date.now()

export function createFormat(lang: string) {
  const locale = lang.startsWith('en') ? 'en-GB' : 'de-DE'
  const day = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short', year: 'numeric' })
  const dayShort = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short' })
  const month = new Intl.DateTimeFormat(locale, { month: 'long', year: 'numeric' })
  const monthShort = new Intl.DateTimeFormat(locale, { month: 'short' })
  const dateTime = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' })
  const relative = new Intl.RelativeTimeFormat(locale, { numeric: 'auto', style: 'long' })
  const number = new Intl.NumberFormat(locale)
  const steps: [Intl.RelativeTimeFormatUnit, number][] = [['year', 31_536_000], ['month', 2_592_000], ['week', 604_800], ['day', 86_400], ['hour', 3_600], ['minute', 60]]
  return {
    /** 12. Nov. 2026 */
    date: (d: string) => day.format(parseDay(d)),
    /** Without the year when it is the current one. */
    dateShort: (d: string) => (parseDay(d).getFullYear() === new Date().getFullYear() ? dayShort : day).format(parseDay(d)),
    /** `2026-11` or a full date to "November 2026" */
    month: (d: string) => month.format(parseDay(`${d.slice(0, 7)}-01`)),
    monthShort: (d: string) => monthShort.format(parseDay(`${d.slice(0, 7)}-01`)),
    dateTime: (instant: string) => dateTime.format(new Date(instant)),
    /** "vor 3 Stunden", for instants */
    ago(instant: string, now = Date.now()): string {
      const seconds = (new Date(instant).getTime() - now) / 1000
      const [unit, size] = steps.find(([, s]) => Math.abs(seconds) >= s) ?? ['minute', 60]
      return relative.format(Math.round(seconds / size), unit)
    },
    /** "in 5 Tagen", "morgen", for calendar days */
    inDays: (d: string) => {
      const n = daysUntil(d)
      return Math.abs(n) >= 60 ? relative.format(Math.round(n / 30.4), 'month') : relative.format(n, 'day')
    },
    /** Amounts arrive as decimal strings; formatting is the only place they become numbers. */
    money: (value: string | number, currency = 'EUR') => new Intl.NumberFormat(locale, { style: 'currency', currency }).format(Number(value)),
    moneyRound: (value: string | number, currency = 'EUR') => new Intl.NumberFormat(locale, { style: 'currency', currency, maximumFractionDigits: 0 }).format(Number(value)),
    number: (n: number) => number.format(n),
    percent: (n: number) => new Intl.NumberFormat(locale, { style: 'percent', maximumFractionDigits: 0 }).format(n),
    bytes(n: number): string {
      const units = ['byte', 'kilobyte', 'megabyte', 'gigabyte', 'terabyte']
      const i = n < 1 ? 0 : Math.min(units.length - 1, Math.floor(Math.log10(n) / 3))
      return new Intl.NumberFormat(locale, { style: 'unit', unit: units[i], unitDisplay: 'short', maximumFractionDigits: i > 1 ? 1 : 0 }).format(n / 1000 ** i)
    },
    list: (items: string[]) => new Intl.ListFormat(locale, { type: 'conjunction' }).format(items),
    iban: (s: string) => s.replace(/\s/g, '').replace(/(.{4})(?=.)/g, '$1 '),
  }
}

export type Format = ReturnType<typeof createFormat>

/** Dates, amounts and sizes in the app language. */
export function useFormat(): Format {
  const { i18n } = useTranslation()
  return useMemo(() => createFormat(i18n.language ?? 'de'), [i18n.language])
}
