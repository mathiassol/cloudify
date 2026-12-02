import { Link } from 'react-router'
import { Checkbox, SkeletonText } from '../components'
import { useRoles } from '../lib/queries'
import { useAuthz } from '../lib/session'
import { pluralise } from '../lib/format'

/** Checkbox list of roles. Roles with grants the signed-in user lacks are disabled. */
export function RolePicker({ value, onChange, disabled }: { value: string[]; onChange: (ids: string[]) => void; disabled?: boolean }) {
  const roles = useRoles()
  const authz = useAuthz()
  if (roles.isPending) return <SkeletonText lines={2} />
  const list = roles.data ?? []
  if (list.length === 0)
    return (
      <p className="field__hint">
        No roles yet. <Link to="/roles">Create a role</Link> to hand out a set of permissions in one go.
      </p>
    )
  return (
    <div className="role-picker">
      {list.map((r) => {
        const delegable = r.grants.every((g) => authz.can(g.action, g.resource))
        const checked = value.includes(r.id)
        return (
          <Checkbox
            key={r.id}
            checked={checked}
            disabled={disabled || (!checked && !delegable)}
            onChange={(on) => onChange(on ? [...value, r.id] : value.filter((x) => x !== r.id))}
            label={r.name}
            description={
              !delegable && !checked
                ? 'Includes permissions you do not hold.'
                : r.description || pluralise(r.grants.length, 'permission')
            }
          />
        )
      })}
    </div>
  )
}
