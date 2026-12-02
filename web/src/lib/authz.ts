// Client-side mirror of internal/authz/authz.go Match semantics. Used only to
// hide UI the user cannot use; the server enforces every check.
import type { Grant } from './types'

export function matchAction(pat: string, action: string): boolean {
  if (pat === '*' || pat === action) return true
  if (pat.endsWith('.*')) return action.startsWith(pat.slice(0, -1))
  return false
}

export function matchResource(pat: string, res: string): boolean {
  if (pat === '*' || pat === '' || pat === res) return true
  if (pat.endsWith(':*')) return res.startsWith(pat.slice(0, -1))
  return false
}

export function match(g: Grant, action: string, resource: string): boolean {
  return matchAction(g.action, action) && matchResource(g.resource, resource)
}

export interface Authz {
  owner: boolean
  grants: Grant[]
  /** Principal may perform action on resource (default: any/"*"). */
  can: (action: string, resource?: string) => boolean
  /** Principal holds action on at least one resource (list pages). */
  canAny: (action: string) => boolean
}

export function makeAuthz(owner: boolean, grants: Grant[]): Authz {
  return {
    owner,
    grants,
    can: (action, resource = '*') => owner || grants.some((g) => match(g, action, resource)),
    canAny: (action) => owner || grants.some((g) => matchAction(g.action, action)),
  }
}

export const NO_AUTHZ: Authz = makeAuthz(false, [])
