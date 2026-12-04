// Projects, environments and compose stacks.
import type { Pod } from './workloads'

export interface Project {
  id: string
  name: string
  description?: string
  environments: string[]
  /** "*" applies to every environment. */
  variables?: Record<string, Record<string, string>>
  createdAt: string
  updatedAt: string
  pods: Pod[]
}

export interface ComposeVariable {
  name: string
  required: boolean
  set: boolean
  secret: boolean
  empty?: boolean
}

export interface ComposeEndpoint {
  pod: string
  service: string
  port: number
  published?: number
  protocol: string
  kind: 'http' | 'tcp' | 'udp'
}

export interface PlannedPod {
  service: string
  spec: { name: string; image: string; aliases?: string[]; volumes?: { name: string; path: string; from?: string }[]; ports?: { port: number; protocol?: string }[] }
  dependsOn?: { pod: string; condition: string }[]
  notes?: string[]
}

export interface ComposePlan {
  project: string
  environment: string
  pods: PlannedPod[]
  endpoints: ComposeEndpoint[]
  variables: ComposeVariable[]
  warnings: string[]
}

export interface ComposeChange {
  pod: string
  service: string
  action: 'create' | 'update' | 'remove' | 'keep' | 'conflict'
}

export interface StackPod {
  service: string
  pod: string
  phase: string
  health?: string
  waiting?: string
}

export interface Stack {
  id: string
  project: string
  environment: string
  state: 'starting' | 'running' | 'failed'
  /** Catalog app (source/id) the stack was deployed from. */
  app?: string
  message?: string
  warnings?: string[]
  endpoints?: ComposeEndpoint[]
  appliedAt: string
  pods: StackPod[]
}

export interface ComposeSource {
  compose: string
  dotenv?: string
  files?: Record<string, string>
  variables?: Record<string, string>
}

export const pk = {
  all: ['projects'] as const,
  one: (id: string) => ['projects', id] as const,
  stacks: ['stacks'] as const,
  stack: (id: string) => ['stacks', id] as const,
}

/** A random password for generated variables. */
export function generateSecret(): string {
  const b = new Uint8Array(18)
  crypto.getRandomValues(b)
  return btoa(String.fromCharCode(...b))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '')
}
