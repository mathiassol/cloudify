import type { InputHTMLAttributes, ReactNode } from 'react'
import { cx } from './cx'

interface ToggleProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'type' | 'onChange'> {
  label?: ReactNode
  description?: ReactNode
  onChange?: (checked: boolean) => void
}

export function Checkbox({ label, description, onChange, className, ...rest }: ToggleProps) {
  return (
    <label className={cx('check', className)}>
      <input type="checkbox" onChange={(e) => onChange?.(e.target.checked)} {...rest} />
      {(label || description) && (
        <span className="check__body">
          {label && <span className="check__label">{label}</span>}
          {description && <span className="check__desc">{description}</span>}
        </span>
      )}
    </label>
  )
}

export function Switch({ label, description, onChange, className, ...rest }: ToggleProps) {
  return (
    <label className={cx('switch', className)}>
      {(label || description) && (
        <span className="switch__text">
          {label && <span className="switch__label">{label}</span>}
          {description && <span className="switch__desc">{description}</span>}
        </span>
      )}
      <input type="checkbox" role="switch" onChange={(e) => onChange?.(e.target.checked)} {...rest} />
    </label>
  )
}
