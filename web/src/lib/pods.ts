// Queries, mutations and display helpers for pods and the other workload
// modules (templates, endpoints, secrets, nodes).
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { notePods } from './authz'
import { api, ApiError } from './api'
import type { Tone } from '../components'
import type {
  Endpoint,
  Isolation,
  NodeView,
  Phase,
  Pod,
  PodSpec,
  RuntimesResponse,
  SecretView,
  Template,
  Zone,
} from './workloads'

/** Status refresh cadence while a workload page is visible. */
export const POLL_MS = 3000

export const wk = {
  pods: ['pods'] as const,
  pod: (id: string) => ['pods', id] as const,
  stats: (id: string) => ['pods', id, 'stats'] as const,
  files: (id: string, path: string) => ['pods', id, 'files', path] as const,
  nodes: ['nodes'] as const,
  templates: ['templates'] as const,
  runtimes: ['runtimes'] as const,
  secrets: (scope = '', target = '') => ['secrets', scope, target] as const,
  endpoints: (pod = '') => ['endpoints', pod] as const,
  zones: ['zones'] as const,
  snapshots: (id: string) => ['pods', id, 'snapshots'] as const,
}

export const podPath = (id: string) => `/pods/${encodeURIComponent(id)}`

/** Pods visible to the caller; refreshes every few seconds while the tab is visible. */
export function usePods(opts: { enabled?: boolean; poll?: boolean } = {}) {
  return useQuery({
    queryKey: wk.pods,
    queryFn: () =>
      api<{ pods: Pod[] }>('/pods').then((r) => {
        const pods = r.pods ?? []
        notePods(pods)
        return pods
      }),
    enabled: opts.enabled ?? true,
    refetchInterval: opts.poll === false ? false : POLL_MS,
  })
}

export function usePod(id: string) {
  const qc = useQueryClient()
  return useQuery({
    queryKey: wk.pod(id),
    queryFn: () => api<{ pod: Pod }>(podPath(id)).then((r) => r.pod),
    refetchInterval: POLL_MS,
    // Seed from the list so navigating from /pods renders instantly.
    initialData: () => qc.getQueryData<Pod[]>(wk.pods)?.find((p) => p.name === id),
    initialDataUpdatedAt: () => qc.getQueryState(wk.pods)?.dataUpdatedAt,
  })
}

export function useNodes(enabled = true) {
  return useQuery({
    queryKey: wk.nodes,
    queryFn: () => api<{ nodes: NodeView[] }>('/nodes').then((r) => r.nodes ?? []),
    enabled,
    refetchInterval: 15_000,
  })
}

export function useTemplates(enabled = true) {
  return useQuery({
    queryKey: wk.templates,
    queryFn: () => api<{ templates: Template[] }>('/templates').then((r) => r.templates ?? []),
    enabled,
    staleTime: 5 * 60_000,
  })
}

export function useRuntimes(enabled = true) {
  return useQuery({ queryKey: wk.runtimes, queryFn: () => api<RuntimesResponse>('/runtimes'), enabled, staleTime: 60_000 })
}

export function useSecrets(scope?: string, target?: string, enabled = true) {
  return useQuery({
    queryKey: wk.secrets(scope, target),
    queryFn: () => api<{ secrets: SecretView[]; node: string }>('/secrets', { query: { scope, target } }),
    enabled,
  })
}

/** True for "this API route does not exist (yet)". */
export function isMissingRoute(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 404 || e.status === 501)
}

export interface EndpointsResult {
  endpoints: Endpoint[]
  /** Endpoints can't be created: Cloudflare isn't configured (or the module is missing). */
  unavailable: boolean
}

export function useEndpoints(pod?: string, enabled = true) {
  return useQuery({
    queryKey: wk.endpoints(pod),
    queryFn: async (): Promise<EndpointsResult> => {
      try {
        const r = await api<{ endpoints: Endpoint[]; configured?: boolean }>('/endpoints', { query: { pod } })
        return { endpoints: r.endpoints ?? [], unavailable: r.configured === false }
      } catch (e) {
        if (isMissingRoute(e)) return { endpoints: [], unavailable: true }
        throw e
      }
    },
    enabled,
    refetchInterval: 10_000,
  })
}

export function useZones(enabled = true) {
  return useQuery({
    queryKey: wk.zones,
    queryFn: async (): Promise<Zone[] | null> => {
      try {
        return (await api<{ zones: Zone[] }>('/zones')).zones ?? []
      } catch (e) {
        if (isMissingRoute(e) || (e instanceof ApiError && e.code === 'cloudflare_not_configured')) return null
        throw e
      }
    },
    enabled,
    staleTime: 5 * 60_000,
  })
}

export type PodAction = 'start' | 'stop' | 'restart'

/** Lifecycle actions; writes the returned pod straight into the caches. */
export function usePodAction() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, action }: { id: string; action: PodAction }) =>
      api<{ pod: Pod }>(`${podPath(id)}/${action}`, { method: 'POST' }).then((r) => r.pod),
    onSuccess: (pod) => {
      qc.setQueryData(wk.pod(pod.name), (old: Pod | undefined) => ({ ...old, ...pod }))
      qc.invalidateQueries({ queryKey: wk.pods, exact: true })
    },
  })
}

// ---------- Display helpers ----------

interface PhaseInfo {
  label: string
  tone: Tone
  /** Transitional: shows a soft pulse. */
  busy?: boolean
}

export function phaseInfo(pod: Pick<Pod, 'status' | 'desired' | 'health'>): PhaseInfo {
  const p: Phase = pod.status?.phase ?? 'pending'
  if (pod.desired === 'stopped' && (p === 'running' || p === 'starting')) return { label: 'Stopping', tone: 'neutral', busy: true }
  if (pod.desired === 'running' && (p === 'stopped' || p === 'exited') && !pod.status.message) return { label: 'Starting', tone: 'accent', busy: true }
  switch (p) {
    case 'running':
      if (pod.health?.status === 'unhealthy') return { label: 'Unhealthy', tone: 'danger' }
      if (pod.health?.status === 'starting') return { label: 'Running (checking)', tone: 'accent' }
      return { label: 'Running', tone: 'success' }
    case 'starting':
      return { label: 'Starting', tone: 'accent', busy: true }
    case 'pending':
      return { label: 'Pending', tone: 'neutral', busy: true }
    case 'stopped':
      return { label: 'Stopped', tone: 'neutral' }
    case 'exited':
      return { label: pod.status.exitCode ? `Exited (${pod.status.exitCode})` : 'Exited', tone: 'warning' }
    case 'failed':
      return { label: 'Failed', tone: 'danger' }
    default:
      return { label: 'Unknown', tone: 'warning' }
  }
}

export function isProblem(pod: Pod): boolean {
  const p = pod.status?.phase
  return p === 'failed' || p === 'unknown' || (p === 'exited' && !!pod.status.exitCode) || (p === 'running' && pod.health?.status === 'unhealthy')
}

export const ISOLATION: Record<Isolation, { label: string; short: string; tech: string; description: string }> = {
  container: {
    label: 'Container',
    short: 'Container',
    tech: 'runc',
    description: 'Fastest and lightest. Shares the server’s kernel. Right for most apps and game servers you trust.',
  },
  sandbox: {
    label: 'Sandbox',
    short: 'Sandbox',
    tech: 'gVisor',
    description: 'A container behind a user-space kernel. A little slower, much harder to escape. Good for code you don’t fully trust.',
  },
  vm: {
    label: 'Virtual machine',
    short: 'VM',
    tech: 'KVM',
    description: 'A full Ubuntu machine with its own kernel. Strongest isolation; needs hardware virtualisation and more memory.',
  },
}

export function formatBytes(n?: number, digits = 1): string {
  if (n === undefined || n === null || !Number.isFinite(n)) return '–'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = n
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(digits).replace(/\.0$/, '')} ${units[i]}`
}

export function formatMB(mb?: number): string {
  if (!mb) return '–'
  return formatBytes(mb * 1024 * 1024)
}

export function formatCPU(cpu?: number): string {
  if (!cpu) return 'Shared'
  return `${cpu % 1 === 0 ? cpu : cpu.toFixed(1)} ${cpu === 1 ? 'core' : 'cores'}`
}

/** "2h 14m" style uptime from an ISO start time. */
export function uptime(since?: string): string {
  if (!since) return '–'
  const s = Math.max(0, (Date.now() - new Date(since).getTime()) / 1000)
  if (s < 60) return `${Math.floor(s)}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 48) return `${h}h ${m % 60}m`
  return `${Math.floor(h / 24)}d ${h % 24}h`
}

/** Editable Spec view of a pod (PATCH bodies are decoded strictly). */
export function podToSpec(p: Pod): PodSpec {
  return {
    name: p.name,
    description: p.description,
    isolation: p.isolation,
    image: p.image,
    command: p.command,
    workingDir: p.workingDir,
    env: p.env,
    cpu: p.cpu,
    memoryMB: p.memoryMB,
    diskGB: p.diskGB,
    volumes: p.volumes,
    ports: p.ports,
    secrets: p.secrets,
    restart: p.restart,
    labels: p.labels,
    template: p.template,
    templateParams: p.templateParams,
    snapshots: p.snapshots,
    healthCheck: p.healthCheck,
    project: p.project,
    environment: p.environment,
    aliases: p.aliases,
    entrypoint: p.entrypoint,
    args: p.args,
    user: p.user,
    shmMB: p.shmMB,
    files: p.files,
    advanced: p.advanced,
    replicas: p.replicas,
    placement: p.placement,
    clusterService: p.clusterService,
    console: p.console,
    query: p.query,
    install: p.install,
    configFiles: p.configFiles,
    stopCommand: p.stopCommand,
  }
}

/** Splits a command line into argv, honouring simple quotes. */
export function splitCommand(s: string): string[] {
  const out: string[] = []
  let cur = ''
  let quote: string | null = null
  let has = false
  for (let i = 0; i < s.length; i++) {
    const c = s[i]
    if (quote) {
      if (c === quote) quote = null
      else if (c === '\\' && quote === '"' && i + 1 < s.length) cur += s[++i]
      else cur += c
    } else if (c === '"' || c === "'") {
      quote = c
      has = true
    } else if (/\s/.test(c)) {
      if (cur || has) out.push(cur)
      cur = ''
      has = false
    } else if (c === '\\' && i + 1 < s.length) {
      cur += s[++i]
      has = true
    } else {
      cur += c
      has = true
    }
  }
  if (cur || has) out.push(cur)
  return out
}

export function joinCommand(argv?: string[]): string {
  if (!argv?.length) return ''
  return argv.map((a) => (a === '' || /[\s"'\\$`]/.test(a) ? `'${a.replace(/'/g, `'\\''`)}'` : a)).join(' ')
}

/** DNS label check mirroring api.ValidName. */
export const DNS_LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

export function podNameError(v: string): string | null {
  if (!v) return 'Choose a name.'
  if (!DNS_LABEL.test(v)) return "Use lowercase letters, digits and '-', starting and ending with a letter or digit."
  return null
}
