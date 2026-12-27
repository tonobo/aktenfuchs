import { CheckIcon, ChevronDownIcon, MinusIcon } from 'lucide-react'
import { Checkbox as RCheckbox, RadioGroup, Switch as RSwitch } from 'radix-ui'
import { createContext, use, useId, type ComponentProps, type ReactNode } from 'react'
import { cn } from '@/lib/cn'

type FieldIds = { id: string; describedBy?: string; invalid: boolean }
const FieldContext = createContext<FieldIds | null>(null)

/** Label, hint and error around one control. The control picks up its id by itself. */
export function Field({ label, hint, error, children, className }: { label: ReactNode; hint?: ReactNode; error?: ReactNode; children: ReactNode; className?: string }) {
  const id = useId()
  const describedBy = [hint ? `${id}-hint` : '', error ? `${id}-error` : ''].filter(Boolean).join(' ') || undefined
  return (
    <div className={cn('flex flex-col gap-1.5', className)}>
      <label htmlFor={id} className="text-sm font-semibold">{label}</label>
      <FieldContext value={{ id, describedBy, invalid: Boolean(error) }}>{children}</FieldContext>
      {hint && <p id={`${id}-hint`} className="text-sm text-ink-2">{hint}</p>}
      {error && <p id={`${id}-error`} role="alert" className="text-sm font-medium text-danger">{error}</p>}
    </div>
  )
}

/** Attributes that tie a custom control to the `Field` around it. */
export function useFieldProps(): { id?: string; 'aria-describedby'?: string; 'aria-invalid'?: true } {
  const field = use(FieldContext)
  return field ? { id: field.id, 'aria-describedby': field.describedBy, 'aria-invalid': field.invalid || undefined } : {}
}

// 16 px on phones: iOS zooms into inputs with smaller text.
export const controlClass =
  'w-full min-w-0 rounded-md border border-line-strong/60 bg-card px-3 text-base text-ink transition-colors duration-150 placeholder:text-ink-3 hover:border-line-strong focus-visible:border-fox focus-visible:outline-offset-0 disabled:opacity-50 aria-invalid:border-danger md:text-sm'

export function Input({ className, ...rest }: ComponentProps<'input'>) {
  return <input {...useFieldProps()} className={cn(controlClass, 'h-11 md:h-10', className)} {...rest} />
}

export function Textarea({ className, ...rest }: ComponentProps<'textarea'>) {
  return <textarea {...useFieldProps()} className={cn(controlClass, 'field-sizing-content min-h-24 py-2.5', className)} {...rest} />
}

/** The native control on purpose: phones show their own picker for it. */
export function Select({ className, children, ...rest }: ComponentProps<'select'>) {
  return (
    <span className={cn('relative block', className)}>
      <select {...useFieldProps()} className={cn(controlClass, 'h-11 appearance-none pr-9 md:h-10')} {...rest}>{children}</select>
      <ChevronDownIcon aria-hidden className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-ink-2" />
    </span>
  )
}

type ToggleProps = { checked: boolean; onCheckedChange: (checked: boolean) => void; label: ReactNode; hint?: ReactNode; disabled?: boolean; className?: string }

/** Takes effect at once. For a choice that is saved later, use `Checkbox`. */
export function Switch({ checked, onCheckedChange, label, hint, disabled, className }: ToggleProps) {
  const id = useId()
  return (
    <div className={cn('flex min-h-11 items-center justify-between gap-4', className)}>
      <label htmlFor={id} className="flex-1">
        <span className="block text-sm font-semibold">{label}</span>
        {hint && <span id={`${id}-hint`} className="block text-sm text-ink-2">{hint}</span>}
      </label>
      <RSwitch.Root
        id={id}
        checked={checked}
        onCheckedChange={onCheckedChange}
        disabled={disabled}
        aria-describedby={hint ? `${id}-hint` : undefined}
        className="touch h-7 w-12 shrink-0 rounded-full bg-line-strong transition-colors duration-200 disabled:opacity-50 data-[state=checked]:bg-spruce"
      >
        <RSwitch.Thumb className="block size-5 translate-x-1 rounded-full bg-card shadow-card transition-transform duration-200 ease-out data-[state=checked]:translate-x-6" />
      </RSwitch.Root>
    </div>
  )
}

const checkboxClass =
  'touch grid size-5 shrink-0 place-items-center rounded-[0.375rem] border-2 border-line-strong bg-card text-on-fox transition-colors duration-150 disabled:opacity-50 data-[state=checked]:border-fox data-[state=checked]:bg-fox data-[state=indeterminate]:border-fox data-[state=indeterminate]:bg-fox'

/** Without a visible label, for lists and tables. */
export function CheckMark({ checked, onCheckedChange, label, disabled, className, ...rest }: { checked: boolean | 'indeterminate'; onCheckedChange: (checked: boolean) => void; label: string; disabled?: boolean; className?: string } & Omit<ComponentProps<'button'>, 'onChange' | 'type' | 'value'>) {
  return (
    <RCheckbox.Root aria-label={label} checked={checked} onCheckedChange={(c) => onCheckedChange(c === true)} disabled={disabled} className={cn(checkboxClass, className)} {...rest}>
      <RCheckbox.Indicator>{checked === 'indeterminate' ? <MinusIcon className="size-3.5" strokeWidth={3.5} /> : <CheckIcon className="size-3.5" strokeWidth={3.5} />}</RCheckbox.Indicator>
    </RCheckbox.Root>
  )
}

export function Checkbox({ checked, onCheckedChange, label, hint, disabled, className }: ToggleProps) {
  const id = useId()
  return (
    <div className={cn('flex min-h-11 items-start gap-3 py-2.5', className)}>
      <RCheckbox.Root id={id} checked={checked} onCheckedChange={(c) => onCheckedChange(c === true)} disabled={disabled} className={checkboxClass}>
        <RCheckbox.Indicator><CheckIcon className="size-3.5" strokeWidth={3.5} /></RCheckbox.Indicator>
      </RCheckbox.Root>
      <label htmlFor={id} className="text-sm">
        <span className="block font-medium">{label}</span>
        {hint && <span className="block text-ink-2">{hint}</span>}
      </label>
    </div>
  )
}

/** Two to four short options of which exactly one is on. */
export function Segmented<V extends string>({ value, onChange, options, label, className }: { value: V; onChange: (value: V) => void; options: { value: V; label: ReactNode; title?: string }[]; label: string; className?: string }) {
  return (
    <RadioGroup.Root aria-label={label} value={value} onValueChange={(v) => onChange(v as V)} orientation="horizontal" className={cn('inline-flex max-w-full gap-0.5 rounded-md bg-press p-0.5', className)}>
      {options.map((o) => (
        <RadioGroup.Item
          key={o.value}
          value={o.value}
          title={o.title}
          aria-label={o.title}
          className="inline-flex h-10 min-w-10 flex-auto items-center justify-center gap-1.5 rounded-[0.625rem] px-3 text-sm font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:text-ink data-[state=checked]:bg-card data-[state=checked]:text-ink data-[state=checked]:shadow-card md:h-9 [&_svg]:size-4"
        >
          {o.label}
        </RadioGroup.Item>
      ))}
    </RadioGroup.Root>
  )
}
