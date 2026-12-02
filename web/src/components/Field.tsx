import { cloneElement, isValidElement, useId, type ReactElement, type ReactNode } from 'react'
import { cx } from './cx'

export interface FieldProps {
  label?: ReactNode
  hint?: ReactNode
  error?: ReactNode
  optional?: boolean
  className?: string
  /** A single control; Field wires id / aria-describedby / aria-invalid onto it. */
  children: ReactElement<Record<string, unknown>>
}

export function Field({ label, hint, error, optional, className, children }: FieldProps) {
  const auto = useId()
  const id = (isValidElement(children) && (children.props.id as string)) || auto
  const hintId = hint ? `${id}-hint` : undefined
  const errId = error ? `${id}-err` : undefined
  const describedBy = [errId, hintId].filter(Boolean).join(' ') || undefined
  const control = isValidElement(children)
    ? cloneElement(children, {
        id,
        'aria-describedby': describedBy,
        'aria-invalid': error ? true : undefined,
      })
    : children
  return (
    <div className={cx('field', className)}>
      {label && (
        <label className="field__label" htmlFor={id}>
          {label}
          {optional && <span className="opt"> (optional)</span>}
        </label>
      )}
      {control}
      {error ? (
        <div className="field__error" id={errId} role="alert">
          {error}
        </div>
      ) : (
        hint && (
          <div className="field__hint" id={hintId}>
            {hint}
          </div>
        )
      )}
    </div>
  )
}
