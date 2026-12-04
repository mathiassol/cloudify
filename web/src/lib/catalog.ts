// The app catalog (internal/catalog).

export interface CatalogVariable {
  name: string
  label: string
  help?: string
  default?: string
  required?: boolean
  secret?: boolean
  /** Fill an empty value with a random string of this length. */
  generate?: number
}

export interface CatalogApp {
  id: string
  name: string
  description: string
  category: string
  tags?: string[]
  website?: string
  icon?: string
  resources: { cpu?: number; memoryMB?: number; diskGB?: number }
  variables?: CatalogVariable[]
  notes?: string
  compose?: string
  source: string
  error?: string
}

export interface CatalogSource {
  id: string
  name: string
  url: string
  ref?: string
  addedAt: string
  syncedAt?: string
  commit?: string
  apps: number
  error?: string
}

export interface CatalogList {
  apps: CatalogApp[]
  categories: string[]
  sources: CatalogSource[]
}

export const ck = {
  all: ['catalog'] as const,
  app: (key: string) => ['catalog', 'app', key] as const,
}

export const appKey = (a: Pick<CatalogApp, 'source' | 'id'>) => `${a.source}/${a.id}`

/** "0.5 CPU · 512 MB · 5 GB disk" */
export function needs(a: CatalogApp): string {
  const r = a.resources ?? {}
  const parts: string[] = []
  if (r.cpu) parts.push(`${r.cpu} CPU`)
  if (r.memoryMB) parts.push(r.memoryMB >= 1024 ? `${(r.memoryMB / 1024).toFixed(r.memoryMB % 1024 ? 1 : 0)} GB memory` : `${r.memoryMB} MB memory`)
  if (r.diskGB) parts.push(`${r.diskGB} GB disk`)
  return parts.join(' · ')
}

/** Random string of n URL-safe characters. */
export function randomValue(n: number): string {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789'
  const b = new Uint8Array(n)
  crypto.getRandomValues(b)
  return Array.from(b, (x) => alphabet[x % alphabet.length]).join('')
}

/** Initial values: defaults and generated secrets. */
export function initialValues(a: CatalogApp): Record<string, string> {
  const out: Record<string, string> = {}
  for (const v of a.variables ?? []) out[v.name] = v.generate ? randomValue(v.generate) : (v.default ?? '')
  return out
}
