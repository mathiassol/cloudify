// Off-site backups: types and helpers shared by Settings → Backups and the pod Backups tab.

export type DestinationType = 's3' | 'sftp' | 'local'

export interface Destination {
  id: string
  name: string
  type: DestinationType
  endpoint?: string
  bucket?: string
  region?: string
  host?: string
  port?: number
  user?: string
  path?: string
  publicKey?: string
  ready: boolean
  location: string
  pods: number
  clusterState?: boolean
  status: { checkedAt?: string; error?: string; size?: number; maintainedAt?: string; clusterStateAt?: string; clusterStateError?: string }
  createdAt: string
}

export interface Retention {
  last?: number
  daily?: number
  weekly?: number
  monthly?: number
}

export interface Plan {
  pod: string
  destination: string
  enabled: boolean
  everyHours: number
  hour: number
  retention: Retention
  mode: 'live' | 'stop'
  dumps: 'auto' | 'off'
  preHook?: string
  postHook?: string
  verify: boolean
  /** Keep the database's change log between backups (restore to any moment). */
  pointInTime?: boolean
  windowDays?: number
}

/** State of a pod's change-log shipping (point-in-time restore). */
export interface PointInTime {
  engine: 'postgres' | 'mysql' | ''
  active: boolean
  activeSince?: string
  shippedAt?: string
  message?: string
  error?: string
}

export type RunStatus = 'running' | 'ok' | 'failed'

export interface Run {
  id: string
  kind: 'backup' | 'restore' | 'verify'
  pod: string
  node: string
  destination: string
  trigger: 'schedule' | 'manual'
  status: RunStatus
  message?: string
  error?: string
  startedAt: string
  finishedAt?: string
  snapshot?: string
  files?: number
  bytes?: number
  added?: number
  app?: string
  target?: string
}

export interface PlanView extends Plan {
  podExists: boolean
  node?: string
  app?: string
  lastRun?: Run
  lastOk?: Run
  lastVerify?: Run
  nextAt?: string
}

export interface BackupSnapshot {
  id: string
  shortId: string
  time: string
  host: string
  tags: string[]
  paths: string[]
  size?: number
  files?: number
  added?: number
  pod: string
}

export interface BackupsOverview {
  destinations: Destination[]
  plans: PlanView[]
  runs: Run[]
}

export interface PodBackup {
  plan?: PlanView
  runs: Run[]
  app?: { name: string; dump: boolean; excluded?: string[]; pointInTime?: boolean }
  pointInTime?: PointInTime
  destinations: { id: string; name: string; type: DestinationType; ready: boolean }[]
}

export const bk = {
  overview: ['backups'] as const,
  pod: (pod: string) => ['backups', 'pod', pod] as const,
  snapshots: (pod: string, dest?: string) => ['backups', 'snapshots', pod, dest ?? ''] as const,
}

export const DEST_TYPES: { key: DestinationType; label: string; hint: string }[] = [
  {
    key: 's3',
    label: 'S3-compatible storage',
    hint: 'AWS S3, Backblaze B2, Cloudflare R2, Wasabi, Scaleway, Hetzner Object Storage or your own MinIO. Create a bucket and an access key limited to it.',
  },
  {
    key: 'sftp',
    label: 'SFTP',
    hint: 'A Hetzner Storage Box, a NAS or any server you can reach over SSH. Cloudify makes a key for it; you add that key to the account.',
  },
  {
    key: 'local',
    label: 'Folder on each server',
    hint: 'A mounted disk or network share (for example /mnt/backups). Each server writes to its own folder, so this protects against mistakes, not against losing the server, unless the folder is a network share.',
  },
]

export const destTypeLabel = (t: string) => ({ s3: 'S3', sftp: 'SFTP', local: 'Folder' })[t] ?? t

export function scheduleLabel(p: Pick<Plan, 'enabled' | 'everyHours' | 'hour'>): string {
  if (!p.enabled) return 'Paused'
  const at = `${String(p.hour).padStart(2, '0')}:00 UTC`
  if (p.everyHours === 168) return `Weekly at ${at}`
  if (p.everyHours === 24) return `Daily at ${at}`
  if (p.everyHours === 1) return 'Every hour'
  return `Every ${p.everyHours} hours`
}

export function retentionLabel(r: Retention): string {
  const parts: string[] = []
  if (r.last) parts.push(`${r.last} latest`)
  if (r.daily) parts.push(`${r.daily} daily`)
  if (r.weekly) parts.push(`${r.weekly} weekly`)
  if (r.monthly) parts.push(`${r.monthly} monthly`)
  return parts.join(', ') || 'Latest only'
}

export const KIND_LABEL: Record<Run['kind'], string> = { backup: 'Backup', restore: 'Restore', verify: 'Test restore' }
