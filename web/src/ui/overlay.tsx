import { XIcon } from 'lucide-react'
import { AlertDialog, Dialog as RDialog, DropdownMenu, Popover as RPopover } from 'radix-ui'
import type { ComponentProps, ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/cn'
import { Button, IconButton } from './button'

const scrim = 'fixed inset-0 z-50 bg-scrim animate-fade data-[state=closed]:animate-leave'

/** Answering a message, such as with "undo", does not close what is open below it. */
const keepForToasts = (e: Event) => e.target instanceof Element && e.target.closest('[data-toasts]') && e.preventDefault()

type OverlayProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: ReactNode
  /** Keeps the title for screen readers only. */
  hideTitle?: boolean
  description?: ReactNode
  children?: ReactNode
  /** Stays visible while the body scrolls. Put the main action last. */
  footer?: ReactNode
}

function Head({ title, hideTitle, description }: Pick<OverlayProps, 'title' | 'hideTitle' | 'description'>) {
  const { t } = useTranslation()
  return (
    <div className={cn('flex items-start gap-4 pt-5 pr-3 pl-5', hideTitle && !description && 'absolute top-0 right-0 z-10 pt-3')}>
      <div className={cn('min-w-0 flex-1', hideTitle && 'sr-only')}>
        <RDialog.Title className="text-lg">{title}</RDialog.Title>
        {description && <RDialog.Description className="mt-1 text-sm text-ink-2">{description}</RDialog.Description>}
      </div>
      <RDialog.Close asChild>
        <IconButton label={t('close')} className="-mt-2"><XIcon /></IconButton>
      </RDialog.Close>
    </div>
  )
}

function Foot({ children }: { children: ReactNode }) {
  return <div className="flex flex-wrap items-center justify-end gap-2 border-t border-line px-5 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))]">{children}</div>
}

/** A short, focused task in the middle of the screen. */
export function Dialog({ open, onOpenChange, title, hideTitle, description, children, footer, size = 'md' }: OverlayProps & { size?: 'sm' | 'md' | 'lg' }) {
  return (
    <RDialog.Root open={open} onOpenChange={onOpenChange}>
      <RDialog.Portal>
        <RDialog.Overlay className={scrim} />
        <RDialog.Content
          {...(description ? {} : { 'aria-describedby': undefined })}
          onInteractOutside={keepForToasts}
          className={cn(
            'fixed top-1/2 left-1/2 z-50 flex max-h-[min(88dvh,48rem,calc(100dvh-2*var(--toast-room)))] w-[calc(100vw-1.5rem)] -translate-1/2 flex-col overflow-hidden rounded-lg bg-sheet shadow-float animate-pop data-[state=closed]:animate-leave',
            size === 'sm' ? 'max-w-sm' : size === 'lg' ? 'max-w-3xl' : 'max-w-lg',
          )}
        >
          <Head title={title} hideTitle={hideTitle} description={description} />
          <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-5 py-4">{children}</div>
          {footer && <Foot>{footer}</Foot>}
        </RDialog.Content>
      </RDialog.Portal>
    </RDialog.Root>
  )
}

/** Longer or browsing content: from below on phones, from the right on wide screens. */
export function Sheet({ open, onOpenChange, title, hideTitle, description, children, footer }: OverlayProps) {
  return (
    <RDialog.Root open={open} onOpenChange={onOpenChange}>
      <RDialog.Portal>
        <RDialog.Overlay className={scrim} />
        <RDialog.Content
          {...(description ? {} : { 'aria-describedby': undefined })}
          onInteractOutside={keepForToasts}
          className="fixed inset-x-0 bottom-0 z-50 flex max-h-[min(88dvh,calc(100dvh-var(--toast-room)))] animate-sheet-up flex-col overflow-hidden rounded-t-lg bg-sheet shadow-float data-[state=closed]:animate-leave md:inset-y-2 md:right-2 md:left-auto md:max-h-none md:w-[min(28rem,calc(100vw-1rem))] md:animate-sheet-side md:rounded-lg"
        >
          <Head title={title} hideTitle={hideTitle} description={description} />
          <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-5 pt-4 pb-[max(1rem,env(safe-area-inset-bottom))]">{children}</div>
          {footer && <Foot>{footer}</Foot>}
        </RDialog.Content>
      </RDialog.Portal>
    </RDialog.Root>
  )
}

/**
 * Only for what cannot be undone (deleting for good, removing a tenant).
 * Everything else acts at once and offers undo in a toast.
 */
export function ConfirmDialog({ open, onOpenChange, title, description, confirmLabel, onConfirm, danger = true, busy, children }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: ReactNode
  description: ReactNode
  confirmLabel: string
  onConfirm: () => void
  danger?: boolean
  /** Set while the request runs. The dialog then stays open until you close it. */
  busy?: boolean
  children?: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <AlertDialog.Root open={open} onOpenChange={onOpenChange}>
      <AlertDialog.Portal>
        <AlertDialog.Overlay className={scrim} />
        <AlertDialog.Content className="fixed top-1/2 left-1/2 z-50 w-[calc(100vw-1.5rem)] max-w-sm -translate-1/2 animate-pop rounded-lg bg-sheet p-5 shadow-float data-[state=closed]:animate-leave">
          <AlertDialog.Title className="text-lg">{title}</AlertDialog.Title>
          <AlertDialog.Description className="mt-2 text-sm text-ink-2">{description}</AlertDialog.Description>
          {children}
          <div className="mt-6 flex flex-wrap justify-end gap-2">
            <AlertDialog.Cancel asChild><Button variant="quiet">{t('cancel')}</Button></AlertDialog.Cancel>
            <AlertDialog.Action asChild>
              <Button
                variant={danger ? 'danger' : 'primary'}
                busy={busy}
                onClick={(e) => {
                  if (busy !== undefined) e.preventDefault()
                  onConfirm()
                }}
              >
                {confirmLabel}
              </Button>
            </AlertDialog.Action>
          </div>
        </AlertDialog.Content>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  )
}

const floating = 'z-50 rounded-md bg-card text-ink shadow-float animate-pop data-[state=closed]:animate-leave'

export function Popover({ trigger, children, align = 'start', open, onOpenChange, className }: { trigger: ReactNode; children: ReactNode; align?: 'start' | 'center' | 'end'; open?: boolean; onOpenChange?: (open: boolean) => void; className?: string }) {
  return (
    <RPopover.Root open={open} onOpenChange={onOpenChange}>
      <RPopover.Trigger asChild>{trigger}</RPopover.Trigger>
      <RPopover.Portal>
        <RPopover.Content align={align} sideOffset={6} collisionPadding={12} className={cn(floating, 'max-h-[var(--radix-popover-content-available-height)] w-72 max-w-[calc(100vw-1.5rem)] overflow-y-auto p-3', className)}>
          {children}
        </RPopover.Content>
      </RPopover.Portal>
    </RPopover.Root>
  )
}

export function Menu({ trigger, children, align = 'end', side = 'bottom' }: { trigger: ReactNode; children: ReactNode; align?: 'start' | 'center' | 'end'; side?: 'top' | 'bottom' | 'right' }) {
  return (
    <DropdownMenu.Root>
      <DropdownMenu.Trigger asChild>{trigger}</DropdownMenu.Trigger>
      <DropdownMenu.Portal>
        <DropdownMenu.Content align={align} side={side} sideOffset={6} collisionPadding={12} className={cn(floating, 'max-h-[var(--radix-dropdown-menu-content-available-height)] min-w-52 max-w-[calc(100vw-1.5rem)] overflow-y-auto p-1.5')}>
          {children}
        </DropdownMenu.Content>
      </DropdownMenu.Portal>
    </DropdownMenu.Root>
  )
}

const itemClass =
  'flex min-h-11 cursor-pointer items-center gap-3 rounded-sm px-3 text-sm font-medium outline-none select-none data-disabled:opacity-40 data-highlighted:bg-hover md:min-h-9 [&_svg]:size-4 [&_svg]:shrink-0 [&_svg]:text-ink-2'

export function MenuItem({ icon, shortcut, danger, children, className, ...rest }: ComponentProps<typeof DropdownMenu.Item> & { icon?: ReactNode; shortcut?: string; danger?: boolean }) {
  return (
    <DropdownMenu.Item className={cn(itemClass, danger && 'text-danger [&_svg]:text-danger!', className)} {...rest}>
      {rest.asChild ? children : (
        <>
          {icon}
          <span className="flex-1">{children}</span>
          {shortcut && <kbd className="font-sans text-xs text-ink-3">{shortcut}</kbd>}
        </>
      )}
    </DropdownMenu.Item>
  )
}

export function MenuRadio<V extends string>({ value, onChange, options }: { value: V; onChange: (value: V) => void; options: { value: V; label: ReactNode; icon?: ReactNode }[] }) {
  return (
    <DropdownMenu.RadioGroup value={value} onValueChange={(v) => onChange(v as V)}>
      {options.map((o) => (
        <DropdownMenu.RadioItem key={o.value} value={o.value} className={cn(itemClass, 'data-[state=checked]:bg-fox-soft data-[state=checked]:text-fox-text')}>
          {o.icon}
          <span className="flex-1">{o.label}</span>
        </DropdownMenu.RadioItem>
      ))}
    </DropdownMenu.RadioGroup>
  )
}

export const MenuSeparator = () => <DropdownMenu.Separator className="mx-2 my-1.5 h-px bg-line" />
export const MenuLabel = ({ children }: { children: ReactNode }) => <DropdownMenu.Label className="px-3 pt-2 pb-1 text-xs font-medium text-ink-2">{children}</DropdownMenu.Label>
