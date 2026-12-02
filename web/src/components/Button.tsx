import { forwardRef, type ButtonHTMLAttributes, type ReactNode } from 'react'
import type { IconComponent } from '../icons'
import { cx } from './cx'

export type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger'

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant
  size?: 'md' | 'sm'
  loading?: boolean
  block?: boolean
  icon?: IconComponent
  /** Render as a square icon-only button; pass aria-label. */
  iconOnly?: boolean
  children?: ReactNode
}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button(
  { variant = 'secondary', size = 'md', loading, block, icon: Icon, iconOnly, className, children, disabled, type = 'button', ...rest },
  ref,
) {
  return (
    <button
      ref={ref}
      type={type}
      className={cx(
        'btn',
        variant !== 'secondary' && `btn--${variant}`,
        size === 'sm' && 'btn--sm',
        block && 'btn--block',
        iconOnly && 'btn--icon',
        loading && 'btn--loading',
        className,
      )}
      disabled={disabled || loading}
      aria-busy={loading || undefined}
      {...rest}
    >
      {Icon && <Icon size={size === 'sm' ? 16 : 18} />}
      {children !== undefined && !iconOnly && <span className="btn__label">{children}</span>}
      {loading && <span className="spinner btn__spinner" aria-hidden />}
    </button>
  )
})
