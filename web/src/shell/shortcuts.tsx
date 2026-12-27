import { Fragment } from 'react'
import { useTranslation } from 'react-i18next'
import { modKey } from '@/lib/hotkeys'
import { Dialog, Kbd } from '@/ui'
import { NAV, SETTINGS } from './nav'

export function ShortcutsDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation('shell')
  const then = t('shortcuts.then')
  const or = t('shortcuts.or')
  const general: [string, string[], string?][] = [
    [t('shortcuts.search'), [modKey, 'K', or, '/']],
    [t('shortcuts.upload'), ['U']],
    ...[...NAV, SETTINGS].map((n): [string, string[]] => {
      const [a = '', b = ''] = n.hotkey.toUpperCase().split(' ')
      return [t('shortcuts.goto', { page: t(`nav.${n.key}`) }), [a, then, b]]
    }),
    [t('undo'), ['Z', or, modKey, 'Z']],
    [t('shortcuts.help'), ['?']],
  ]
  const inbox: [string, string[]][] = [
    [t('shortcuts.next'), ['J']],
    [t('shortcuts.previous'), ['K']],
    [t('shortcuts.confirm'), ['Enter']],
  ]
  const archive: [string, string[]][] = [
    [t('shortcuts.next'), ['J']],
    [t('shortcuts.previous'), ['K']],
    [t('shortcuts.select'), ['X']],
    [t('shortcuts.clear'), ['Esc']],
  ]
  const rows = (list: [string, string[], string?][]) => (
    <dl className="grid grid-cols-[1fr_auto] items-center gap-x-6 gap-y-2.5 text-sm">
      {list.map(([label, parts]) => (
        <Fragment key={label}>
          <dt>{label}</dt>
          <dd className="flex items-center justify-end gap-1.5">
            {parts.map((p, i) => (p === then || p === or ? <span key={i} className="text-ink-2">{p}</span> : <Kbd key={i}>{p}</Kbd>))}
          </dd>
        </Fragment>
      ))}
    </dl>
  )
  return (
    <Dialog open={open} onOpenChange={onOpenChange} title={t('shortcuts.title')}>
      {rows(general)}
      <h3 className="mt-6 mb-3 border-t border-line pt-4 text-sm">{t('shortcuts.list')}</h3>
      {rows(inbox)}
      <h3 className="mt-6 mb-3 border-t border-line pt-4 text-sm">{t('shortcuts.archive')}</h3>
      {rows(archive)}
    </Dialog>
  )
}
