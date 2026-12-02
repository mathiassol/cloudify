// Cloudify self-update API (/api/v1/system/*). Anyone signed in may read;
// starting, rolling back or cancelling needs the system.update grant.
import { useQuery } from '@tanstack/react-query'
import { api, ApiError } from './api'
import type { Authz } from './authz'

export type Priority = 'low' | 'normal' | 'high' | 'critical'
export type PodsImpact = 'none' | 'vm-restart' | 'restart'

/** User-facing downtime estimate. Every string is a finished sentence. */
export interface Downtime {
  rolling: boolean
  servers: number
  consoleSeconds: number
  console: string
  podsImpact: PodsImpact
  pods: string
  connections?: string
  summary: string
}

export interface ReleaseView {
  version: string
  publishedAt: string
  priority: Priority
  security: boolean
  summary: string
  notes?: string
  minUpgradeFrom?: string
  impact: { pods: PodsImpact; stateMigration?: boolean; extraDowntimeSeconds?: number; notes?: string }
  pageUrl?: string
  prerelease?: boolean
  installedOn: string[]
  downtime: Downtime
}

export type NodeUpdateView = {
  id: string
  name: string
  online: boolean
  version: string
  previous?: string
  installed: string[]
  managed: boolean
  phase?: string
}

export type StepState = 'pending' | 'downloading' | 'ready' | 'switching' | 'probation' | 'done' | 'rolled-back' | 'failed' | 'skipped'

export interface PlanStep {
  node: string
  state: StepState
  from?: string
  to?: string
  message?: string
  updatedAt: string
}

export interface PlanView {
  id: string
  target?: string
  rollback?: boolean
  order: string[]
  status: 'running' | 'done' | 'failed' | 'cancelled'
  createdBy?: string
  createdAt: string
  message?: string
  downtime: Downtime
  progress: PlanStep[]
}

export interface HistoryEntry {
  id: string
  node: string
  nodeName: string
  from: string
  to: string
  result: 'success' | 'rolled-back' | 'failed'
  reason?: string
  started: string
  finished: string
  plan?: string
}

export interface UpdateOverview {
  current: string
  channel: string
  checkedAt: string
  checkError?: string
  latest: ReleaseView | null
  available: ReleaseView[]
  updateAvailable: boolean
  urgency: '' | Priority
  security: boolean
  nodes: NodeUpdateView[] | null
  plan: PlanView | null
  lastPlan: PlanView | null
  history: HistoryEntry[] | null
  rollbackEstimate: Downtime
}

export interface VersionInfo {
  version: string
  commit: string
  node: string
}

export const uk = {
  overview: ['system', 'update'] as const,
  releases: ['system', 'releases'] as const,
  version: ['system', 'version'] as const,
}

export const ACT_UPDATE = 'system.update'
export const canUpdate = (a: Authz) => a.can(ACT_UPDATE)

const BANNER_POLL_MS = 10 * 60_000
const PLAN_POLL_MS = 2_000

/**
 * The update overview. `live` polls every 2s while a plan runs (the Updates
 * page); otherwise it refreshes every 10 minutes (the shell banner). Both share
 * one cache entry, so the fastest mounted observer wins.
 */
export function useUpdateOverview(opts: { live?: boolean; enabled?: boolean } = {}) {
  return useQuery({
    queryKey: uk.overview,
    queryFn: () => api<UpdateOverview>('/system/update'),
    enabled: opts.enabled ?? true,
    staleTime: opts.live ? 0 : 60_000,
    refetchInterval: (q) => {
      const running = q.state.data?.plan?.status === 'running'
      if (opts.live) return running || isReconnecting(q.state.error) ? PLAN_POLL_MS : 30_000
      return running ? 5_000 : BANNER_POLL_MS
    },
    refetchIntervalInBackground: false,
    // While a server restarts mid-update, requests fail for a few seconds:
    // keep the last good data and quietly try again on the next tick.
    retry: (count, err) => !(err instanceof ApiError && err.status >= 400 && err.status < 500 && err.status !== 429) && count < 1,
    retryDelay: 1_000,
  })
}

export function useReleases(enabled = true) {
  return useQuery({
    queryKey: uk.releases,
    queryFn: () => api<{ releases: ReleaseView[] }>('/system/releases').then((r) => r.releases ?? []),
    enabled,
    staleTime: 60_000,
  })
}

export function useVersion() {
  return useQuery({ queryKey: uk.version, queryFn: () => api<VersionInfo>('/system/version'), staleTime: 5 * 60_000 })
}

/** A failure that means "the server is restarting" rather than a real error. */
export function isReconnecting(err: unknown): boolean {
  if (!err) return false
  if (err instanceof ApiError) return err.status === 0 || err.status === 502 || err.status === 503 || err.status === 504
  return err instanceof TypeError
}

/** Compare dotted versions ("v1.4.2", "1.5.0-rc.1"); unparsable ("dev") sorts oldest. */
export function compareVersions(a: string, b: string): number {
  const pa = parse(a)
  const pb = parse(b)
  if (!pa && !pb) return a < b ? -1 : a > b ? 1 : 0
  if (!pa) return -1
  if (!pb) return 1
  for (let i = 0; i < 3; i++) if (pa.n[i] !== pb.n[i]) return pa.n[i] < pb.n[i] ? -1 : 1
  if (pa.pre === pb.pre) return 0
  if (!pa.pre) return 1
  if (!pb.pre) return -1
  return pa.pre < pb.pre ? -1 : 1
}

function parse(v: string): { n: number[]; pre: string } | null {
  const m = /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?/.exec(v.trim())
  return m ? { n: [Number(m[1]), Number(m[2]), Number(m[3])], pre: m[4] ?? '' } : null
}

/** "v1.4.2" for display; "dev" stays as is. */
export function vlabel(v?: string): string {
  if (!v) return 'unknown'
  return /^\d/.test(v) ? `v${v}` : v
}

export const PRIORITY_LABEL: Record<Priority, string> = {
  low: 'Low priority',
  normal: 'Recommended',
  high: 'Important',
  critical: 'Critical',
}

export const STEP_LABEL: Record<StepState, string> = {
  pending: 'Waiting',
  downloading: 'Downloading',
  ready: 'Downloaded',
  switching: 'Restarting',
  probation: 'Health-checking',
  done: 'Done',
  'rolled-back': 'Returned to previous version',
  failed: 'Failed',
  skipped: 'Skipped',
}

export function stepTone(s: StepState): 'neutral' | 'accent' | 'success' | 'warning' | 'danger' {
  switch (s) {
    case 'done':
      return 'success'
    case 'downloading':
    case 'ready':
    case 'switching':
    case 'probation':
      return 'accent'
    case 'rolled-back':
      return 'warning'
    case 'failed':
      return 'danger'
    default:
      return 'neutral'
  }
}

export const isActiveStep = (s: StepState) => s === 'downloading' || s === 'ready' || s === 'switching' || s === 'probation'
