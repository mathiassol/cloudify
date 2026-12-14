// Shapes mirror internal/pods, internal/templates, internal/secrets,
// internal/nodes and internal/hardware (Go). Keep in sync with the json tags.

export type Isolation = 'container' | 'sandbox' | 'vm'
export type RestartPolicy = 'always' | 'on-failure' | 'never'
export type Phase = 'pending' | 'starting' | 'running' | 'stopped' | 'exited' | 'failed' | 'unknown'

export interface Volume {
  name: string
  path: string
  /** A volume of another pod on the same server, shared with this one. */
  from?: string
  readOnly?: boolean
}

/** A file mounted read-only into the pod (compose configs and secrets). */
export interface PodFile {
  path: string
  content: string
  mode?: number
}

/** Options that weaken isolation (needs the pods.advanced permission). Containers only. */
export interface AdvancedOptions {
  privileged?: boolean
  hostNetwork?: boolean
  capAdd?: string[]
  capDrop?: string[]
  devices?: string[]
  gpus?: string
  sysctls?: Record<string, string>
  ulimits?: Record<string, { soft: number; hard: number }>
  extraHosts?: string[]
  readOnlyRootFS?: boolean
  init?: boolean
  seccompUnconfined?: boolean
}

/** Runtime fields the forms do not edit but must keep on save. */
export interface RuntimeExtras {
  entrypoint?: string[]
  args?: string[]
  user?: string
  shmMB?: number
  files?: PodFile[]
  advanced?: AdvancedOptions
}

export interface Port {
  name?: string
  port: number
  protocol: 'tcp' | 'udp'
}

export interface SecretRef {
  name: string
  env?: string
  file?: string
}

export interface SnapshotPolicy {
  enabled: boolean
  intervalHours?: number
  keep?: number
  /** Copies kept on other servers. */
  copies?: number
}

export interface Snapshot {
  id: string
  pod: string
  node: string
  createdAt: string
  size: number
  sha256: string
  /** Node ids holding a copy. */
  locations: string[] | null
  reason: string
  isolation?: string
}

export interface PodStatus {
  phase: Phase
  message?: string
  ip?: string
  startedAt?: string
  exitCode?: number
  restarts?: number
  observedGeneration?: number
  updatedAt: string
}

export type HealthCheckType = 'http' | 'tcp' | 'command'

/** How the pod's server checks that the app works. */
export interface HealthCheck {
  type: HealthCheckType | ''
  port?: number
  path?: string
  command?: string
  intervalSeconds?: number
  timeoutSeconds?: number
  failures?: number
  graceSeconds?: number
  restart?: boolean
}

export interface HealthState {
  status: 'starting' | 'healthy' | 'unhealthy'
  message?: string
  since: string
  restarts?: number
}

export interface Pod {
  id: string
  name: string
  description?: string
  node: string
  isolation: Isolation
  image: string
  command?: string[]
  workingDir?: string
  env?: Record<string, string>
  cpu?: number
  memoryMB?: number
  diskGB?: number
  volumes?: Volume[]
  ports?: Port[]
  secrets?: SecretRef[]
  restart: RestartPolicy
  template?: string
  templateParams?: Record<string, unknown>
  labels?: Record<string, string>
  snapshots?: SnapshotPolicy
  healthCheck?: HealthCheck
  replicas?: number
  placement?: Placement
  /** Reachable from every pod and server as <name>.cluster.internal. */
  clusterService?: boolean
  /** Commands can be typed into the program (game servers). */
  console?: boolean
  /** How to ask the game server for its players. */
  query?: GameQuery
  /** Runs once before the first start (game server eggs). */
  install?: { image: string; entrypoint?: string[]; script: string; volume: string }
  /** Edited before every start (egg config files). */
  configFiles?: { file: string; parser: string; volume?: string; find: Record<string, string> }[]
  /** Typed into the console to stop gracefully. */
  stopCommand?: string
  health?: HealthState
  /** What the game server said last. */
  players?: Players
  replicaOf?: string
  surge?: boolean
  project?: string
  environment?: string
  aliases?: string[]
  entrypoint?: string[]
  args?: string[]
  user?: string
  shmMB?: number
  files?: PodFile[]
  advanced?: AdvancedOptions
  desired: 'running' | 'stopped'
  generation: number
  status: PodStatus
  createdAt: string
  createdBy?: string
  updatedAt: string
  /** View-only fields (GET /pods). */
  nodeName?: string
  nodeOnline?: boolean
}

/** Input for POST /pods and PATCH /pods/{id} (decoded strictly server-side). */
export interface PodSpec {
  name: string
  description?: string
  node?: string
  isolation?: Isolation
  image: string
  command?: string[]
  workingDir?: string
  env?: Record<string, string>
  cpu?: number
  memoryMB?: number
  diskGB?: number
  volumes?: Volume[]
  ports?: Port[]
  secrets?: SecretRef[]
  restart?: RestartPolicy
  labels?: Record<string, string>
  template?: string
  templateParams?: Record<string, unknown>
  snapshots?: SnapshotPolicy
  healthCheck?: HealthCheck
  replicas?: number
  placement?: Placement
  /** Reachable from every pod and server as <name>.cluster.internal. */
  clusterService?: boolean
  /** Commands can be typed into the program (game servers). */
  console?: boolean
  /** How to ask the game server for its players. */
  query?: GameQuery
  /** Runs once before the first start (game server eggs). */
  install?: { image: string; entrypoint?: string[]; script: string; volume: string }
  /** Edited before every start (egg config files). */
  configFiles?: { file: string; parser: string; volume?: string; find: Record<string, string> }[]
  /** Typed into the console to stop gracefully. */
  stopCommand?: string
  project?: string
  environment?: string
  aliases?: string[]
  entrypoint?: string[]
  args?: string[]
  user?: string
  shmMB?: number
  files?: PodFile[]
  advanced?: AdvancedOptions
  start?: boolean
}

export interface PodStats {
  cpuSeconds: number
  memoryBytes: number
  memoryLimit?: number
  pids?: number
  time: string
}

export interface RuntimeInfo {
  available: boolean
  reason?: string
}

export interface RuntimesResponse {
  node: string
  runtimes: Partial<Record<Isolation, RuntimeInfo>>
  networkError?: string
}

export interface ExecResult {
  exitCode: number
  stdout: string
  stderr: string
  truncated?: boolean
  timedOut?: boolean
  duration: string
}

export interface FileEntry {
  name: string
  path: string
  dir: boolean
  size: number
  mode: string
  modTime: string
  link?: boolean
  virtual?: boolean
}

export interface FileListing {
  path: string
  entries: FileEntry[]
  volumesOnly: boolean
}

// ---------- Templates ----------

export type ParamType = 'string' | 'int' | 'bool' | 'enum' | 'list'

export interface TemplateParam {
  key: string
  label: string
  type: ParamType
  options?: string[]
  default?: unknown
  required?: boolean
  help?: string
}

export interface EndpointHint {
  port: number
  protocol: 'http' | 'tcp' | 'udp'
  srv?: string
  label?: string
  optional?: boolean
}

export interface Template {
  id: string
  name: string
  description: string
  category: string
  icon: string
  params: TemplateParam[]
  secrets?: { name: string; generate: number; env?: string; file?: string }[]
  endpoints?: EndpointHint[]
  notes?: string
  builtin: boolean
}

export interface DeployPreview {
  spec: PodSpec
  endpoints: EndpointHint[] | null
  notes?: string
}

export interface DeployResult {
  pod: Pod
  endpoints?: unknown[]
  endpointError?: string
  suggestedEndpoints: EndpointHint[] | null
  notes?: string
}

// ---------- Endpoints ----------

export type EndpointKind = 'http' | 'tcp' | 'udp'
export type EndpointState = 'active' | 'pending' | 'error' | 'needs_forward'

export interface Zone {
  id: string
  name: string
}

export interface Endpoint {
  id: string
  host: string
  zone?: string
  kind: EndpointKind
  pod: string
  port: number
  publicPort?: number
  srv?: string
  status?: EndpointStatusInfo
  createdAt: string
  /** HTTP options. */
  path?: string
  stripPath?: boolean
  redirect?: string
  httpsOnly?: boolean
  headers?: Record<string, string>
  auth?: { user: string }
  allowIps?: string[]
  accessEmails?: string[]
  mode?: 'tunnel' | 'direct'
}

export interface EndpointStatusInfo {
  state: EndpointState
  message?: string
  forwardHint?: string
  /** Where the DNS record points. */
  publicIp?: string
  /** The pod's server has its own public IP (no router to pass). */
  direct?: boolean
  /** Opened automatically on the router. */
  upnp?: boolean
  /** Another server accepts connections and forwards them over the mesh. */
  via?: string
  viaName?: string
}

// ---------- DNS ----------

export type DNSOwner = 'console' | 'endpoint' | 'relay' | 'orphan' | ''

export interface DNSRecordView {
  id: string
  type: string
  name: string
  content?: string
  data?: Record<string, unknown>
  proxied: boolean
  ttl?: number
  comment?: string
  priority?: number
  owner: DNSOwner
  ownerRef?: string
  label?: string
}

// ---------- Secrets ----------

export type SecretScope = 'global' | 'machine' | 'project' | 'pod'

export interface SecretView {
  id: string
  name: string
  scope: SecretScope
  target?: string
  description?: string
  createdAt: string
  updatedAt: string
  updatedBy?: string
  version: number
}

// ---------- Nodes ----------

export interface Hardware {
  hostname: string
  os: string
  kernel: string
  arch: string
  cpu: { model: string; cores: number; threads: number; kvm: boolean }
  memoryMB: number
  memFreeMB: number
  disks: { mount: string; device: string; fs: string; totalGB: number; freeGB: number }[] | null
  gpus: { vendor: string; name: string; pci: string }[] | null
  nics: { name: string; mac?: string; addrs: string[] | null }[] | null
  publicIp?: string
  runtimes: { container: boolean; sandbox: boolean; vm: boolean }
  cgroupV2: boolean
  detectedAt: string
}

/** Which servers a pod may run on. */
export interface Placement {
  /** Server labels its server must have. */
  labels?: Record<string, string>
  /** Stays on its server: draining and failover leave it there. */
  pin?: boolean
  /** Pods of the same group prefer different servers. */
  spread?: string
}

export interface NodeView {
  id: string
  name: string
  hardware: Hardware
  subnetIndex: number
  lanIp?: string
  publicIp?: string
  version: string
  joinedAt: string
  lastSeen: string
  labels?: Record<string, string>
  cordoned?: boolean
  online: boolean
  self: boolean
  peer?: PeerLink
}

/** How this server reaches another one. */
export interface PeerLink {
  connected: boolean
  lastSync?: string
  /** Mesh path: direct-lan | direct-internet | relay | connecting; absent without the mesh. */
  path?: string
  rttMs?: number
}

export interface JoinToken {
  command: string
  token: string
  expiresAt: string
}

export interface GameQuery {
  protocol: 'minecraft' | 'source'
  port: number
}

export interface Players {
  online: number
  max: number
  names?: string[]
  version?: string
  name?: string
  error?: string
  checkedAt: string
}
