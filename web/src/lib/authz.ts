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

// Pods belong to a project environment; grants on "project:shop" or
// "project:shop/prod" cover them (mirrors authz.SetParents on the server).
const podParents = new Map<string, string[]>()

/** Remember which project environment each pod is in (fed by the pods list). */
export function notePods(pods: { name: string; project?: string; environment?: string }[]) {
  podParents.clear()
  for (const p of pods) {
    if (p.project) podParents.set(`pod:${p.name}`, [`project:${p.project}/${p.environment || 'production'}`, `project:${p.project}`])
  }
}

/** Resources that contain resource, innermost first. */
export function parentsOf(resource: string): string[] {
  const out = [...(podParents.get(resource) ?? [])]
  const m = /^project:([^/]+)\/./.exec(resource)
  if (m) out.push(`project:${m[1]}`)
  return out
}

function holds(grants: Grant[], action: string, resource: string): boolean {
  return [resource, ...parentsOf(resource)].some((r) => grants.some((g) => match(g, action, r)))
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
    can: (action, resource = '*') => owner || holds(grants, action, resource),
    canAny: (action) => owner || grants.some((g) => matchAction(g.action, action)),
  }
}

export const NO_AUTHZ: Authz = makeAuthz(false, [])
