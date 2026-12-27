import { Link } from '@tanstack/react-router'
import { CheckIcon } from 'lucide-react'
import { memo, useRef, type MouseEvent, type PointerEvent } from 'react'
import { useTranslation } from 'react-i18next'
import type { Document } from '@/api'
import { DocumentAmount, DocumentBadges, DocumentByline, DocumentThumb, TagChip, useCategoryName } from '@/components/document'
import { cn } from '@/lib/cn'

export type RowProps = {
  doc: Document
  chosen: boolean
  selecting: boolean
  onToggle: (doc: Document, range?: boolean) => void
}

const PRESS_MS = 450
const MOVED = 10

/** Selecting: a long press on touch screens, Shift for a range, and plain clicks once something is chosen. */
function useSelectable({ doc, selecting, onToggle }: Omit<RowProps, 'chosen'>) {
  const press = useRef<{ timer: ReturnType<typeof setTimeout>; x: number; y: number } | null>(null)
  const pressed = useRef(false)
  const cancel = () => {
    clearTimeout(press.current?.timer)
    press.current = null
  }
  return {
    onPointerDown: (e: PointerEvent) => {
      pressed.current = false
      if (e.pointerType === 'mouse' || selecting) return
      const timer = setTimeout(() => {
        pressed.current = true
        press.current = null
        navigator.vibrate?.(12)
        onToggle(doc)
      }, PRESS_MS)
      press.current = { timer, x: e.clientX, y: e.clientY }
    },
    onPointerMove: (e: PointerEvent) => press.current && Math.hypot(e.clientX - press.current.x, e.clientY - press.current.y) > MOVED && cancel(),
    onPointerUp: cancel,
    onPointerCancel: cancel,
    // The browser's own menu for links would come up together with ours.
    onContextMenu: (e: MouseEvent) => (press.current || pressed.current) && e.preventDefault(),
    onClick: (e: MouseEvent) => {
      if (pressed.current) {
        pressed.current = false
        e.preventDefault()
      } else if (selecting || e.shiftKey) {
        if (e.ctrlKey || e.metaKey) return
        e.preventDefault()
        onToggle(doc, e.shiftKey)
      }
    },
  }
}

/** On phones a long press starts selecting, so there is nothing to show before. */
const HIDDEN = 'max-md:hidden md:opacity-0 md:group-hover:opacity-100 md:focus-visible:opacity-100'

/** Lighter than `CheckMark` from `ui`, because hundreds of them come and go while scrolling. */
function Tick({ chosen, title, className, onClick }: { chosen: boolean; title: string; className: string; onClick: (e: MouseEvent) => void }) {
  const { t } = useTranslation('archive')
  return (
    <button type="button" role="checkbox" aria-checked={chosen} aria-label={t('select.one', { title })} onClick={onClick} className={cn('touch grid shrink-0 place-items-center border-2', chosen && 'border-fox bg-fox text-on-fox', className)}>
      {chosen && <CheckIcon className="size-3.5" strokeWidth={3.5} />}
    </button>
  )
}

const touchClass = 'select-none [-webkit-touch-callout:none] [-webkit-user-drag:none]'

export const ListRow = memo(function ListRow({ doc, chosen, selecting, onToggle }: RowProps) {
  const categoryName = useCategoryName()
  const select = useSelectable({ doc, selecting, onToggle })
  return (
    <div className={cn('group relative -mx-3 flex items-center rounded-md md:-ml-8 transition-colors duration-150 has-[a:focus-visible]:bg-hover', chosen ? 'bg-fox-soft' : 'hover:bg-hover')}>
      <Tick
        chosen={chosen}
        title={doc.title}
        onClick={(e) => onToggle(doc, e.shiftKey)}
        className={cn('ml-3 size-5 rounded-[0.375rem] md:ml-1.5', !chosen && 'border-line-strong bg-card', !selecting && HIDDEN)}
      />
      <Link
        to="/documents/$documentId"
        params={{ documentId: doc.id }}
        data-row
        {...select}
        className={cn('flex min-w-0 flex-1 items-center gap-3.5 py-2.5 pr-3 pl-4 md:pl-1.5 focus-visible:outline-offset-[-2px] md:gap-4', touchClass)}
      >
        <DocumentThumb doc={doc} size="sm" />
        <span className="min-w-0 flex-1">
          <span className="block font-semibold max-md:line-clamp-2 md:truncate">{doc.title}</span>
          <DocumentByline doc={doc} />
          <DocumentBadges doc={doc} className="mt-1.5 xl:hidden" />
        </span>
        <DocumentBadges doc={doc} className="max-w-72 justify-end max-xl:hidden" />
        <span className="flex w-44 shrink-0 items-center gap-1 overflow-hidden max-lg:hidden">
          {doc.tags.slice(0, 2).map((tag) => <TagChip key={tag.id} tag={tag} />)}
          {doc.tags.length > 2 && <span className="num shrink-0 text-xs text-ink-2">+{doc.tags.length - 2}</span>}
        </span>
        <span className="w-28 shrink-0 truncate text-sm text-ink-2 max-lg:hidden">{doc.category && categoryName(doc.category)}</span>
        <span className="shrink-0 text-right text-sm md:w-24 md:text-base"><DocumentAmount doc={doc} /></span>
      </Link>
    </div>
  )
})

export const GridCard = memo(function GridCard({ doc, chosen, selecting, onToggle }: RowProps) {
  const select = useSelectable({ doc, selecting, onToggle })
  return (
    <div className="group relative">
      <Link to="/documents/$documentId" params={{ documentId: doc.id }} data-row {...select} className={cn('block rounded-md outline-offset-4', touchClass)}>
        <span className="relative block">
          <DocumentThumb doc={doc} size="fill" className={cn('transition-[translate] duration-200 ease-out md:group-hover:-translate-y-0.5', chosen && '[&>span:last-child]:ring-3! [&>span:last-child]:ring-fox!')} />
          {chosen && <span aria-hidden className="absolute inset-0 rounded-[0.25rem] bg-fox/12" />}
        </span>
        <span className="mt-2.5 line-clamp-2 text-sm font-semibold">{doc.title}</span>
        <DocumentByline doc={doc} className="text-xs!" />
        <DocumentAmount doc={doc} className="mt-0.5 block text-sm" />
        <DocumentBadges doc={doc} className="mt-1.5" />
      </Link>
      <Tick
        chosen={chosen}
        title={doc.title}
        onClick={(e) => onToggle(doc, e.shiftKey)}
        className={cn('absolute! top-2 right-2 size-6 rounded-full', !chosen && 'border-white bg-black/35', !selecting && HIDDEN)}
      />
    </div>
  )
})
