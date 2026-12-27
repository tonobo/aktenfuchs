import { useEffect, type ReactNode } from 'react'
import { cn } from '@/lib/cn'

/**
 * Frame of every page: heading, actions, content. Also sets the window title.
 * `width`: `text` for reading and forms, `list` for most pages, `full` for split views.
 */
export function Page({ title, meta, actions, children, width = 'list', heading = true, className }: { title: string; meta?: ReactNode; actions?: ReactNode; children: ReactNode; width?: 'text' | 'list' | 'full'; heading?: boolean; className?: string }) {
  useDocumentTitle(heading ? title : undefined)
  return (
    // Same left edge for all widths: the heading stays under the search field from page to page.
    <div className={cn('mx-auto w-full animate-rise px-4 pt-2 pb-10 md:px-8', width === 'full' ? 'max-w-none' : 'max-w-[76rem]', className)}>
      {heading && (
        <header className="flex min-h-14 flex-wrap items-center gap-x-4 gap-y-2 pb-4">
          <h1 className="text-2xl">{title}</h1>
          {meta && <div className="text-sm text-ink-2">{meta}</div>}
          {actions && <div className="ml-auto flex flex-wrap items-center gap-2">{actions}</div>}
        </header>
      )}
      {width === 'text' ? <div className="max-w-[48rem]">{children}</div> : children}
    </div>
  )
}

export function useDocumentTitle(title: string | undefined) {
  useEffect(() => {
    if (title !== undefined) document.title = title ? `${title} · aktenfuchs` : 'aktenfuchs'
  }, [title])
}
