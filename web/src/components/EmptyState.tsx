import type { ReactNode } from 'react'
import type { IconComponent } from '../icons'
import { cx } from './cx'

export function EmptyState({
  icon: Icon,
  title,
  description,
  actions,
  compact,
  className,
}: {
  icon?: IconComponent
  title: ReactNode
  description?: ReactNode
  actions?: ReactNode
  compact?: boolean
  className?: string
}) {
  return (
    <div className={cx('empty', compact && 'empty--compact', className)}>
      {Icon && (
        <div className="empty__icon">
          <Icon size={28} />
        </div>
      )}
      <h3 className="empty__title">{title}</h3>
      {description && <p className="empty__desc">{description}</p>}
      {actions && <div className="empty__actions">{actions}</div>}
    </div>
  )
}
