import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { IconBack } from '../icons'

export function PageHeader({
  title,
  description,
  actions,
  back,
}: {
  title: ReactNode
  description?: ReactNode
  actions?: ReactNode
  back?: { to: string; label: string }
}) {
  return (
    <header className="page-head">
      <div className="grow">
        {back && (
          <Link to={back.to} className="page-head__back">
            <IconBack size={16} />
            {back.label}
          </Link>
        )}
        <h1 className="page-head__title">{title}</h1>
        {description && <p className="page-head__desc">{description}</p>}
      </div>
      {actions && <div className="page-head__actions">{actions}</div>}
    </header>
  )
}
