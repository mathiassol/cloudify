import { Link } from 'react-router'
import { EmptyState } from '../components'
import { IconSearch } from '../icons'

export function NotFound() {
  return (
    <EmptyState
      icon={IconSearch}
      title="Page not found"
      description="The address may be mistyped, or the page has moved."
      actions={
        <Link to="/" className="btn">
          <span className="btn__label">Go to overview</span>
        </Link>
      }
    />
  )
}
