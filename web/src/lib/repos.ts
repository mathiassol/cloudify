// Git deploys (internal/builds).

export type RepoKind = 'auto' | 'dockerfile' | 'compose' | 'railpack'
export type RepoAuth = 'none' | 'token' | 'ssh' | 'account'
export type DeployState =
  | 'queued'
  | 'cloning'
  | 'building'
  | 'deploying'
  | 'live'
  | 'failed'
  | 'cancelled'
  | 'superseded'
  | 'awaiting-approval'

export type GitProvider = 'github' | 'gitlab' | 'gitea' | 'forgejo'

/** A connected Git host account (GitHub App or access token). */
export interface GitAccount {
  id: string
  provider: GitProvider
  url: string
  login?: string
  org?: string
  name: string
  repos: number
  hooks: boolean
  hookNote?: string
  installUrl?: string
  appUrl?: string
  installations?: { id: number; account: string }[]
}

/** A repository an account can reach. */
export interface RemoteRepo {
  id: number
  fullName: string
  cloneUrl: string
  webUrl?: string
  defaultBranch?: string
  private: boolean
}

export interface Repo {
  id: string
  url: string
  branch?: string
  environment: string
  auth: RepoAuth
  username?: string
  publicKey?: string
  hasSecret: boolean
  kind: RepoKind
  path?: string
  context?: string
  buildArgs?: Record<string, string>
  port?: number
  healthPath?: string
  env?: Record<string, string>
  memoryMB?: number
  node: string
  autoDeploy?: boolean
  previews?: boolean
  previewHost?: string
  provider?: string
  hasStatusToken?: boolean
  account?: string
  remote?: string
  createdAt: string
  updatedAt: string
  last?: { id: string; state: DeployState; commit?: string; at: string }
}

export interface Deploy {
  id: string
  repo: string
  node: string
  branch?: string
  commit?: string
  message?: string
  author?: string
  kind?: RepoKind
  trigger: string
  state: DeployState
  step?: string
  images?: Record<string, string>
  error?: string
  rollbackOf?: string
  environment?: string
  pr?: number
  url?: string
  ref?: string
  fork?: string
  approvedBy?: string
  createdAt: string
  startedAt?: string
  finishedAt?: string
}

export const rk = {
  all: ['repos'] as const,
  one: (id: string) => ['repos', id] as const,
  deploys: (id: string) => ['repos', id, 'deploys'] as const,
  accounts: ['git-accounts'] as const,
  accountRepos: (id: string) => ['git-accounts', id, 'repos'] as const,
}

export const DONE: DeployState[] = ['live', 'failed', 'cancelled', 'superseded']
/** Not finished, but nothing happens until someone acts. */
export const IDLE: DeployState[] = [...DONE, 'awaiting-approval']

export const STATE_TONE: Record<DeployState, 'success' | 'danger' | 'accent' | 'neutral' | 'warning'> = {
  queued: 'neutral',
  cloning: 'accent',
  building: 'accent',
  deploying: 'accent',
  live: 'success',
  failed: 'danger',
  cancelled: 'neutral',
  superseded: 'neutral',
  'awaiting-approval': 'warning',
}

export const STATE_LABEL: Record<DeployState, string> = {
  queued: 'Queued',
  cloning: 'Cloning',
  building: 'Building',
  deploying: 'Deploying',
  live: 'Live',
  failed: 'Failed',
  cancelled: 'Cancelled',
  superseded: 'Replaced',
  'awaiting-approval': 'Awaiting approval',
}

export const KIND_LABEL: Record<RepoKind, string> = {
  auto: 'Detect',
  dockerfile: 'Dockerfile',
  compose: 'Compose file',
  railpack: 'No Dockerfile (Railpack)',
}

/** "my-app" from https://github.com/me/My_App.git or git@host:me/my-app.git */
export function nameFromURL(url: string): string {
  const m = /([^/:]+?)(\.git)?\/?$/.exec(url.trim())
  return (m?.[1] ?? '')
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 50)
}

export const shortCommit = (c?: string) => (c ?? '').slice(0, 8)
