import type { HTMLAttributes, ReactNode } from 'react'
import type { IconComponent } from '../icons'
import { cx } from './cx'

export interface PanelProps extends Omit<HTMLAttributes<HTMLElement>, 'title'> {
  title?: ReactNode
  description?: ReactNode
  actions?: ReactNode
  footer?: ReactNode
  /** Body without padding (lists / tables that run edge to edge). */
  flush?: boolean
  /** Simple padded panel without the head/body structure. */
  padded?: boolean
}

/** A surface one step darker than the canvas. Use for grouped content. */
export function Panel({ title, description, actions, footer, flush, padded, className, children, ...rest }: PanelProps) {
  if (padded) {
    return (
      <section className={cx('panel', 'panel--pad', className)} {...rest}>
        {children}
      </section>
    )
  }
  return (
    <section className={cx('panel', className)} {...rest}>
      {(title || actions) && (
        <header className="panel__head">
          <div className="grow">
            {title && <h2 className="panel__title">{title}</h2>}
            {description && <p className="panel__desc">{description}</p>}
          </div>
          {actions && <div className="row">{actions}</div>}
        </header>
      )}
      <div className={cx('panel__body', flush && 'panel__body--flush')}>{children}</div>
      {footer && <footer className="panel__foot">{footer}</footer>}
    </section>
  )
}

export const Card = Panel

export function Callout({
  tone = 'neutral',
  icon: Icon,
  title,
  children,
  className,
}: {
  tone?: 'neutral' | 'accent' | 'success' | 'warning' | 'danger'
  icon?: IconComponent
  title?: ReactNode
  children?: ReactNode
  className?: string
}) {
  return (
    <div className={cx('callout', tone !== 'neutral' && `callout--${tone}`, className)} role={tone === 'danger' ? 'alert' : undefined}>
      {Icon && <Icon size={18} />}
      <div className="grow">
        {title && <div className="callout__title">{title}</div>}
        {children}
      </div>
    </div>
  )
}
