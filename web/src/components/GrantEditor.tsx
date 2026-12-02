import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { api } from '../lib/api'
import { matchAction } from '../lib/authz'
import { useAuthz } from '../lib/session'
import type { Grant, GrantDef } from '../lib/types'
import { IconAdd, IconClose } from '../icons'
import { Button } from './Button'
import { Checkbox } from './Checkbox'
import { Input } from './Input'
import { SkeletonText } from './Skeleton'
import { Segmented } from './Tabs'
import { Callout } from './Panel'
import { IconInfo } from '../icons'

export const CATALOG_KEY = ['grants', 'catalog'] as const

export function useGrantCatalog() {
  return useQuery({
    queryKey: CATALOG_KEY,
    queryFn: () => api<{ actions: GrantDef[] }>('/grants/catalog').then((r) => r.actions ?? []),
    staleTime: 5 * 60_000,
  })
}

function groupDefs(defs: GrantDef[]): [string, GrantDef[]][] {
  const m = new Map<string, GrantDef[]>()
  for (const d of defs) {
    const g = d.group || 'Other'
    if (!m.has(g)) m.set(g, [])
    m.get(g)!.push(d)
  }
  return [...m.entries()]
}

const isAll = (r: string) => r === '*' || r === ''

/**
 * Grouped checklist of grantable actions. Actions with a resource `kind`
 * can be scoped to all resources of that kind or to specific ids.
 * Grants outside the catalog (wildcards, future modules) are preserved.
 */
export function GrantEditor({
  value,
  onChange,
  disabled,
  checkDelegation = true,
}: {
  value: Grant[]
  onChange: (next: Grant[]) => void
  disabled?: boolean
  /** Disable actions the signed-in user does not hold (the server rejects them). */
  checkDelegation?: boolean
}) {
  const catalog = useGrantCatalog()
  const authz = useAuthz()
  const [specificMode, setSpecificMode] = useState<Record<string, boolean>>({})
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [custom, setCustom] = useState({ action: '', resource: '' })

  const defs = catalog.data ?? []
  const known = useMemo(() => new Set(defs.map((d) => d.action)), [defs])
  const others = value.filter((g) => !known.has(g.action))

  if (catalog.isPending) return <SkeletonText lines={4} />
  if (catalog.isError) return <Callout tone="danger">Could not load the list of permissions.</Callout>

  const setFor = (action: string, grants: Grant[]) => onChange([...value.filter((g) => g.action !== action), ...grants])

  const addResource = (d: GrantDef) => {
    let raw = (drafts[d.action] ?? '').trim()
    if (!raw) return
    if (!raw.includes(':')) raw = `${d.kind}:${raw}`
    const existing = value.filter((g) => g.action === d.action && !isAll(g.resource))
    if (!existing.some((g) => g.resource === raw)) setFor(d.action, [...existing, { action: d.action, resource: raw }])
    setDrafts((s) => ({ ...s, [d.action]: '' }))
  }

  const addCustom = () => {
    const action = custom.action.trim()
    const resource = custom.resource.trim() || '*'
    if (!action) return
    if (!value.some((g) => g.action === action && g.resource === resource)) onChange([...value, { action, resource }])
    setCustom({ action: '', resource: '' })
  }

  return (
    <div className="grants">
      {groupDefs(defs).map(([group, items]) => (
        <div key={group}>
          <div className="grants__group-title">{group}</div>
          <div className="grants__list">
            {items.map((d) => {
              const mine = value.filter((g) => g.action === d.action)
              const all = mine.some((g) => isAll(g.resource))
              const specific = mine.filter((g) => !isAll(g.resource))
              const scoped = !all && (specific.length > 0 || specificMode[d.action])
              const checked = mine.length > 0 || !!specificMode[d.action]
              const holds = !checkDelegation || authz.can(d.action, '*')
              const holdsAny = !checkDelegation || authz.canAny(d.action)
              return (
                <div className="grant-row" key={d.action}>
                  <div className="grant-row__top">
                    <Checkbox
                      checked={checked}
                      disabled={disabled || (!checked && !holdsAny)}
                      onChange={(on) => {
                        setSpecificMode((s) => ({ ...s, [d.action]: false }))
                        setFor(d.action, on ? [{ action: d.action, resource: '*' }] : [])
                      }}
                      label={d.label}
                      description={holdsAny ? d.description : `${d.description}. You can only hand out permissions you hold.`}
                    />
                    <span className="grant-row__action">{d.action}</span>
                  </div>
                  {d.kind && checked && (
                    <div className="grant-row__scope">
                      <Segmented
                        label={`Scope of ${d.label}`}
                        value={scoped ? 'specific' : 'all'}
                        onChange={(k) => {
                          if (disabled) return
                          if (k === 'all') {
                            setSpecificMode((s) => ({ ...s, [d.action]: false }))
                            setFor(d.action, [{ action: d.action, resource: '*' }])
                          } else {
                            setSpecificMode((s) => ({ ...s, [d.action]: true }))
                            setFor(d.action, specific)
                          }
                        }}
                        options={[
                          { key: 'all', label: `Every ${d.kind}` },
                          { key: 'specific', label: `Specific ${d.kind}s` },
                        ]}
                      />
                      {scoped && (
                        <>
                          <div className="chips">
                            {specific.map((g) => (
                              <span className="chip" key={g.resource}>
                                {g.resource}
                                <button
                                  type="button"
                                  aria-label={`Remove ${g.resource}`}
                                  disabled={disabled}
                                  onClick={() => setFor(d.action, specific.filter((x) => x.resource !== g.resource))}
                                >
                                  <IconClose size={14} />
                                </button>
                              </span>
                            ))}
                            {specific.length === 0 && <span className="field__hint">Add at least one {d.kind} id, for example {d.kind}:mc</span>}
                          </div>
                          <div className="row" style={{ flexWrap: 'nowrap' }}>
                            <Input
                              size="sm"
                              mono
                              placeholder={`${d.kind}:id`}
                              value={drafts[d.action] ?? ''}
                              disabled={disabled}
                              aria-label={`Add ${d.kind} id`}
                              onChange={(e) => setDrafts((s) => ({ ...s, [d.action]: e.target.value }))}
                              onKeyDown={(e) => {
                                if (e.key === 'Enter') {
                                  e.preventDefault()
                                  addResource(d)
                                }
                              }}
                            />
                            <Button size="sm" icon={IconAdd} onClick={() => addResource(d)} disabled={disabled}>
                              Add
                            </Button>
                          </div>
                        </>
                      )}
                    </div>
                  )}
                  {!holds && checked && all && checkDelegation && (
                    <span className="field__hint" style={{ paddingLeft: 28 }}>
                      You only hold this for some resources, so saving it for every {d.kind ?? 'resource'} will be refused.
                    </span>
                  )}
                </div>
              )
            })}
          </div>
        </div>
      ))}

      <div>
        <div className="grants__group-title">Advanced</div>
        <div className="grants__list">
          <div className="grant-row">
            <span className="field__hint">
              Raw grants that are not in the list above, such as wildcards like <code>pods.*</code>. Use with care.
            </span>
            {others.length > 0 && (
              <div className="chips">
                {others.map((g) => (
                  <span className="chip" key={`${g.action}@${g.resource}`}>
                    {g.action}
                    {isAll(g.resource) ? '' : ` on ${g.resource}`}
                    <button
                      type="button"
                      aria-label={`Remove ${g.action}`}
                      disabled={disabled}
                      onClick={() => onChange(value.filter((x) => !(x.action === g.action && x.resource === g.resource)))}
                    >
                      <IconClose size={14} />
                    </button>
                  </span>
                ))}
              </div>
            )}
            <div
              className="row"
              onKeyDown={(e) => {
                // No nested <form>: the editor often lives inside a dialog form.
                if (e.key === 'Enter' && (e.target as HTMLElement).tagName === 'INPUT') {
                  e.preventDefault()
                  addCustom()
                }
              }}
            >
              <Input
                size="sm"
                mono
                placeholder="action, e.g. pods.*"
                aria-label="Grant action"
                value={custom.action}
                disabled={disabled}
                onChange={(e) => setCustom((c) => ({ ...c, action: e.target.value }))}
                style={{ flex: '2 1 160px' }}
              />
              <Input
                size="sm"
                mono
                placeholder="resource (default *)"
                aria-label="Grant resource"
                value={custom.resource}
                disabled={disabled}
                onChange={(e) => setCustom((c) => ({ ...c, resource: e.target.value }))}
                style={{ flex: '1 1 120px' }}
              />
              <Button size="sm" icon={IconAdd} onClick={addCustom} disabled={disabled || !custom.action.trim()}>
                Add
              </Button>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}

/** Read-only grant list, labelled from the catalog when possible. */
export function GrantList({ grants, empty = 'No permissions.' }: { grants: Grant[]; empty?: string }) {
  const catalog = useGrantCatalog()
  if (grants.length === 0)
    return (
      <Callout icon={IconInfo} tone="neutral">
        {empty}
      </Callout>
    )
  const label = (action: string) => {
    const d = catalog.data?.find((x) => x.action === action)
    if (d) return d.label
    if (action === '*') return 'Everything'
    const covered = catalog.data?.filter((x) => matchAction(action, x.action)).length
    return covered ? `All ${action.replace(/\.\*$/, '')} permissions` : action
  }
  const byAction = new Map<string, string[]>()
  for (const g of grants) {
    if (!byAction.has(g.action)) byAction.set(g.action, [])
    byAction.get(g.action)!.push(g.resource || '*')
  }
  return (
    <ul className="list grant-list">
      {[...byAction.entries()].map(([action, resources]) => (
        <li key={action}>
          <div className="list__main">
            <div className="list__title">{label(action)}</div>
            <div className="list__meta mono">{action}</div>
          </div>
          <div className="chips">
            {resources.map((r) => (
              <span key={r} className="chip chip--static">
                {isAll(r) ? 'all' : r}
              </span>
            ))}
          </div>
        </li>
      ))}
    </ul>
  )
}
