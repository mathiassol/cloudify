import type { ReactNode } from 'react'
import { Badge, Button, Disclosure, Field, Input, Segmented, Select, Switch, TagInput, cx } from '../../components'
import { IconAdd, IconTrash } from '../../icons'
import { ISOLATION, joinCommand, podNameError, splitCommand } from '../../lib/pods'
import { AdvancedOptionsEditor } from './AdvancedOptions'
import type { AdvancedOptions, Isolation, NodeView, PodSpec, RestartPolicy, RuntimeExtras, SecretRef, Template, TemplateParam } from '../../lib/workloads'

// ---------- Custom pod spec ----------

export interface SpecDraft {
  name: string
  description: string
  image: string
  isolation: Isolation
  node: string
  cpu: string
  memoryMB: string
  diskGB: string
  /** Copies to run (empty or 1: one). */
  replicas: string
  /** Placement: "disk=ssd, gpu=yes". */
  needsLabels: string
  pin: boolean
  spread: string
  clusterService: boolean
  console: boolean
  queryProtocol: '' | 'minecraft' | 'source'
  queryPort: string
  restart: RestartPolicy
  command: string
  workingDir: string
  env: { k: string; v: string }[]
  ports: { name: string; port: string; protocol: 'tcp' | 'udp' }[]
  volumes: { name: string; path: string; from?: string; readOnly?: boolean }[]
  secrets: SecretRef[]
  /** Carried through untouched on edit. */
  template?: string
  templateParams?: Record<string, unknown>
  labels?: Record<string, string>
  snapshots?: PodSpec['snapshots']
  healthCheck?: PodSpec['healthCheck']
  project?: string
  environment?: string
  aliases?: string[]
  /** Kept as they are (set by compose import or the API). */
  extras?: RuntimeExtras
  advanced?: AdvancedOptions
}

export function emptyDraft(): SpecDraft {
  return {
    name: '',
    description: '',
    image: '',
    isolation: 'container',
    node: '',
    cpu: '',
    memoryMB: '',
    diskGB: '',
    replicas: '',
    needsLabels: '',
    pin: false,
    spread: '',
    clusterService: false,
    console: false,
    queryProtocol: '',
    queryPort: '',
    restart: 'always',
    command: '',
    workingDir: '',
    env: [],
    ports: [],
    volumes: [],
    secrets: [],
  }
}

export function specToDraft(s: PodSpec): SpecDraft {
  return {
    name: s.name ?? '',
    description: s.description ?? '',
    image: s.image ?? '',
    isolation: s.isolation ?? 'container',
    node: s.node ?? '',
    cpu: s.cpu ? String(s.cpu) : '',
    memoryMB: s.memoryMB ? String(s.memoryMB) : '',
    diskGB: s.diskGB ? String(s.diskGB) : '',
    replicas: s.replicas && s.replicas > 1 ? String(s.replicas) : '',
    needsLabels: Object.entries(s.placement?.labels ?? {})
      .map(([k, v]) => `${k}=${v}`)
      .join(', '),
    pin: !!s.placement?.pin,
    spread: s.placement?.spread ?? '',
    clusterService: !!s.clusterService,
    console: !!s.console,
    queryProtocol: s.query?.protocol ?? '',
    queryPort: s.query ? String(s.query.port) : '',
    restart: s.restart ?? 'always',
    command: joinCommand(s.command),
    workingDir: s.workingDir ?? '',
    env: Object.entries(s.env ?? {})
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([k, v]) => ({ k, v })),
    ports: (s.ports ?? []).map((p) => ({ name: p.name ?? '', port: String(p.port), protocol: p.protocol ?? 'tcp' })),
    volumes: (s.volumes ?? []).map((v) => ({ ...v })),
    secrets: (s.secrets ?? []).map((x) => ({ ...x })),
    template: s.template,
    templateParams: s.templateParams,
    labels: s.labels,
    snapshots: s.snapshots,
    healthCheck: s.healthCheck,
    project: s.project,
    environment: s.environment,
    aliases: s.aliases,
    extras: { entrypoint: s.entrypoint, args: s.args, user: s.user, shmMB: s.shmMB, files: s.files },
    advanced: s.advanced,
  }
}

export function draftToSpec(d: SpecDraft): PodSpec {
  const env: Record<string, string> = {}
  for (const { k, v } of d.env) if (k.trim()) env[k.trim()] = v
  const spec: PodSpec = {
    name: d.name.trim().toLowerCase(),
    image: d.image.trim(),
    isolation: d.isolation,
    restart: d.restart,
  }
  if (d.description.trim()) spec.description = d.description.trim()
  if (d.node) spec.node = d.node
  if (Number(d.cpu) > 0) spec.cpu = Number(d.cpu)
  if (Number(d.memoryMB) > 0) spec.memoryMB = Math.round(Number(d.memoryMB))
  if (Number(d.diskGB) > 0) spec.diskGB = Math.round(Number(d.diskGB))
  if (Number(d.replicas) > 1) spec.replicas = Math.round(Number(d.replicas))
  if (d.clusterService) spec.clusterService = true
  if (d.console) spec.console = true
  if (d.queryProtocol && Number(d.queryPort) > 0) spec.query = { protocol: d.queryProtocol, port: Math.round(Number(d.queryPort)) }
  const labels = parseLabels(d.needsLabels)
  if (Object.keys(labels).length || d.pin || d.spread.trim()) {
    spec.placement = {
      ...(Object.keys(labels).length ? { labels } : {}),
      ...(d.pin ? { pin: true } : {}),
      ...(d.spread.trim() ? { spread: d.spread.trim().toLowerCase() } : {}),
    }
  }
  const cmd = splitCommand(d.command)
  if (cmd.length) spec.command = cmd
  if (d.workingDir.trim()) spec.workingDir = d.workingDir.trim()
  if (Object.keys(env).length) spec.env = env
  const ports = d.ports.filter((p) => p.port).map((p) => ({ ...(p.name.trim() ? { name: p.name.trim() } : {}), port: Number(p.port), protocol: p.protocol }))
  if (ports.length) spec.ports = ports
  const vols = d.volumes
    .filter((v) => v.path.trim())
    .map((v) => ({ name: v.name.trim(), path: v.path.trim(), ...(v.from ? { from: v.from } : {}), ...(v.readOnly ? { readOnly: true } : {}) }))
  if (vols.length) spec.volumes = vols
  const secrets = d.secrets.filter((s) => s.name.trim()).map((s) => ({ name: s.name.trim(), ...(s.env ? { env: s.env } : {}), ...(s.file ? { file: s.file } : {}) }))
  if (secrets.length) spec.secrets = secrets
  if (d.template) spec.template = d.template
  if (d.templateParams) spec.templateParams = d.templateParams
  if (d.labels && Object.keys(d.labels).length) spec.labels = d.labels
  if (d.snapshots) spec.snapshots = d.snapshots
  if (d.healthCheck) spec.healthCheck = d.healthCheck
  if (d.project) {
    spec.project = d.project
    spec.environment = d.environment
    spec.aliases = d.aliases
  }
  const x = d.extras ?? {}
  if (x.entrypoint?.length) spec.entrypoint = x.entrypoint
  if (x.args?.length) spec.args = x.args
  if (x.user) spec.user = x.user
  if (x.shmMB) spec.shmMB = x.shmMB
  if (x.files?.length) spec.files = x.files
  if (d.advanced && Object.values(d.advanced).some((v) => (Array.isArray(v) ? v.length : v && (typeof v !== 'object' || Object.keys(v).length)))) {
    spec.advanced = d.advanced
  }
  return spec
}

/** "disk=ssd, gpu=yes" → { disk: 'ssd', gpu: 'yes' } (entries without = are skipped). */
function parseLabels(s: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const part of s.split(/[,\s]+/)) {
    const i = part.indexOf('=')
    if (i > 0) out[part.slice(0, i)] = part.slice(i + 1)
  }
  return out
}

export function draftErrors(d: SpecDraft, mode: 'create' | 'edit') {
  const e: Record<string, string | null> = {}
  e.name = mode === 'create' ? podNameError(d.name.trim().toLowerCase()) : null
  e.image = !d.image.trim() && d.isolation !== 'vm' ? 'Enter an image, e.g. nginx:alpine.' : null
  e.memoryMB = d.memoryMB && !(Number(d.memoryMB) > 0) ? 'Enter a number of megabytes.' : null
  e.cpu = d.cpu && !(Number(d.cpu) > 0) ? 'Enter a number of cores.' : null
  e.needsLabels = d.needsLabels.split(/[,\s]+/).some((p) => p && !/^[^=\s]+=/.test(p)) ? 'Write labels as key=value, separated by commas.' : null
  e.spread = d.spread.trim() && !/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(d.spread.trim().toLowerCase()) ? 'Use lowercase letters, digits and -.' : null
  e.replicas =
    d.replicas && !(Number(d.replicas) >= 1 && Number(d.replicas) <= 20)
      ? 'Run 1 to 20 copies.'
      : Number(d.replicas) > 1 && d.volumes.some((v) => v.from)
        ? 'A pod that uses another pod’s volume runs one copy.'
        : null
  e.ports = d.ports.some((p) => p.port && !(Number(p.port) >= 1 && Number(p.port) <= 65535)) ? 'Ports are 1 to 65535.' : null
  e.volumes = d.volumes.some((v) => v.path.trim() && (!v.path.startsWith('/') || v.path.trim() === '/')) ? 'Volume paths are absolute, like /data.' : null
  e.env = d.env.some((x) => x.k && /[=\s]/.test(x.k)) ? 'Variable names can’t contain spaces or =.' : null
  e.secrets = d.secrets.some((s) => s.name && !s.env && !s.file) ? 'Each secret needs an environment variable or a file.' : null
  return e
}

export const hasErrors = (e: Record<string, string | null>) => Object.values(e).some(Boolean)

export function SpecForm({
  value: d,
  onChange,
  mode,
  nodes,
  availability,
  submitted,
}: {
  value: SpecDraft
  onChange: (d: SpecDraft) => void
  mode: 'create' | 'edit'
  nodes?: NodeView[]
  /** Which isolation levels some server can run (undefined = unknown). */
  availability?: Partial<Record<Isolation, boolean>>
  submitted: boolean
}) {
  const set = <K extends keyof SpecDraft>(k: K, v: SpecDraft[K]) => onChange({ ...d, [k]: v })
  const errs = draftErrors(d, mode)
  const show = (k: string) => (submitted ? errs[k] : null)
  const vm = d.isolation === 'vm'

  return (
    <div className="stack" style={{ ['--gap' as string]: '28px' }}>
      <section className="form-section">
        <h3 className="form-section__title">Basics</h3>
        <div className="stack">
          <div className={mode === 'create' ? 'form-grid' : undefined}>
            {mode === 'create' && (
              <Field label="Name" hint="Lowercase letters, digits and dashes. Used in addresses and permissions." error={show('name') ?? (d.name && errs.name)}>
                <Input mono autoFocus autoComplete="off" spellCheck={false} value={d.name} onChange={(e) => set('name', e.target.value.toLowerCase().replace(/\s/g, '-'))} placeholder="my-app" />
              </Field>
            )}
            <Field label={vm ? 'OS image' : 'Image'} hint={vm ? 'Defaults to ubuntu-24.04.' : 'Any OCI image, e.g. nginx:alpine or ghcr.io/owner/app:1.2.'} error={show('image')}>
              <Input mono autoComplete="off" spellCheck={false} value={d.image} onChange={(e) => set('image', e.target.value)} placeholder={vm ? 'ubuntu-24.04' : 'nginx:alpine'} />
            </Field>
          </div>
          <Field label="Description" optional>
            <Input value={d.description} onChange={(e) => set('description', e.target.value)} placeholder="What this pod is for" />
          </Field>
        </div>
      </section>

      {mode === 'create' && (
        <section className="form-section">
          <h3 className="form-section__title">Isolation</h3>
          <IsolationPicker value={d.isolation} onChange={(v) => set('isolation', v)} availability={availability} />
          {nodes && nodes.length > 1 && (
            <Field label="Server" className="mt-16" hint="Automatic picks the online server with the most free memory that supports this isolation.">
              <Select value={d.node} onChange={(e) => set('node', e.target.value)}>
                <option value="">Automatic</option>
                {nodes.map((n) => (
                  <option key={n.id} value={n.id} disabled={!n.online || !n.hardware.runtimes[d.isolation]}>
                    {n.name}
                    {!n.online ? ' (offline)' : !n.hardware.runtimes[d.isolation] ? ` (no ${ISOLATION[d.isolation].short.toLowerCase()} support)` : ''}
                  </option>
                ))}
              </Select>
            </Field>
          )}
        </section>
      )}

      <section className="form-section">
        <h3 className="form-section__title">Resources</h3>
        <div className={cx('form-grid', vm && 'form-grid--3')}>
          <Field label="CPU cores" optional hint={vm ? 'Defaults to 2.' : 'Empty shares all cores fairly.'} error={show('cpu')}>
            <Input type="number" min={0} step={0.25} value={d.cpu} onChange={(e) => set('cpu', e.target.value)} placeholder={vm ? '2' : 'Shared'} />
          </Field>
          <Field label="Memory (MB)" optional hint={vm ? 'Defaults to 2048.' : 'Empty means no cap.'} error={show('memoryMB')}>
            <Input type="number" min={0} step={256} value={d.memoryMB} onChange={(e) => set('memoryMB', e.target.value)} placeholder={vm ? '2048' : 'No cap'} />
          </Field>
          {!vm && (
            <Field
              label="Copies"
              optional
              hint={
                d.volumes.length
                  ? 'Spread over the servers; endpoints balance over them. Each copy has its own volumes.'
                  : 'Spread over the servers; endpoints balance over them, and a server can go without downtime.'
              }
              error={show('replicas')}
            >
              <Input type="number" min={1} max={20} value={d.replicas} onChange={(e) => set('replicas', e.target.value)} placeholder="1" />
            </Field>
          )}
          {vm ? (
            <Field label="Disk (GB)" optional hint="Defaults to 20.">
              <Input type="number" min={4} value={d.diskGB} onChange={(e) => set('diskGB', e.target.value)} placeholder="20" />
            </Field>
          ) : (
            <Field label="Disk budget (GB)" optional hint="For its volumes. You are told at 90%; the pod keeps running.">
              <Input type="number" min={1} value={d.diskGB} onChange={(e) => set('diskGB', e.target.value)} placeholder="No budget" />
            </Field>
          )}
        </div>
      </section>

      <section className="form-section">
        <h3 className="form-section__title">Placement</h3>
        <p className="form-section__desc">Which servers it may run on. Label servers under Servers.</p>
        <div className="form-grid">
          <Field label="Only on servers labelled" optional hint="key=value, separated by commas." error={show('needsLabels')}>
            <Input mono value={d.needsLabels} onChange={(e) => set('needsLabels', e.target.value)} placeholder="disk=ssd" />
          </Field>
          <Field label="Spread group" optional hint="Pods of the same group prefer different servers." error={show('spread')}>
            <Input mono value={d.spread} onChange={(e) => set('spread', e.target.value)} placeholder="none" />
          </Field>
        </div>
        <Switch
          checked={d.pin}
          onChange={(v) => set('pin', v)}
          label="Keep on its server"
          description="Draining the server and automatic failover leave it where it is. Moving it by hand still works."
        />
        <Switch
          checked={d.clusterService}
          onChange={(v) => set('clusterService', v)}
          label="Cluster service"
          description={`Every pod and server can reach it as ${d.name || 'name'}.cluster.internal, for example a registry or a package cache.`}
        />
      </section>

      <section className="form-section">
        <h3 className="form-section__title">Game server</h3>
        <p className="form-section__desc">A console to type commands into, and player counts.</p>
        <Switch
          checked={d.console}
          onChange={(v) => set('console', v)}
          label="Console"
          description="Type commands into the program from the Logs tab and schedules, as in a game server console. Restarts the pod."
        />
        <div className="form-grid">
          <Field label="Ask for players with" optional>
            <Select value={d.queryProtocol} onChange={(e) => set('queryProtocol', e.target.value as SpecDraft['queryProtocol'])}>
              <option value="">Nothing</option>
              <option value="minecraft">Minecraft (Java)</option>
              <option value="source">Steam query (CS2, Rust, Valheim, ARK, …)</option>
            </Select>
          </Field>
          {d.queryProtocol && (
            <Field label="Query port" hint={d.queryProtocol === 'minecraft' ? 'Usually 25565.' : 'The game\'s query port, often the game port + 1.'}>
              <Input mono value={d.queryPort} onChange={(e) => set('queryPort', e.target.value)} placeholder={d.queryProtocol === 'minecraft' ? '25565' : '27015'} />
            </Field>
          )}
        </div>
      </section>

      <section className="form-section">
        <h3 className="form-section__title">Ports</h3>
        <p className="form-section__desc">Ports the app listens on. Publish them later as endpoints.</p>
        <RowsEditor
          rows={d.ports}
          onChange={(v) => set('ports', v)}
          blank={{ name: '', port: '', protocol: 'tcp' as 'tcp' | 'udp' }}
          addLabel="Add port"
          error={show('ports')}
          render={(r, upd) => (
            <>
              <Input size="sm" mono value={r.name} onChange={(e) => upd({ ...r, name: e.target.value })} placeholder="name" aria-label="Port name" className="rows__sm" />
              <Input size="sm" type="number" value={r.port} onChange={(e) => upd({ ...r, port: e.target.value })} placeholder="8080" aria-label="Port" className="rows__sm" />
              <Select size="sm" value={r.protocol} onChange={(e) => upd({ ...r, protocol: e.target.value as 'tcp' | 'udp' })} aria-label="Protocol" className="rows__xs">
                <option value="tcp">TCP</option>
                <option value="udp">UDP</option>
              </Select>
            </>
          )}
        />
      </section>

      <section className="form-section">
        <h3 className="form-section__title">Volumes</h3>
        <p className="form-section__desc">Folders that persist across restarts and updates. Everything else is reset when the pod is recreated.</p>
        <RowsEditor
          rows={d.volumes}
          onChange={(v) => set('volumes', v)}
          blank={{ name: '', path: '' }}
          addLabel="Add volume"
          error={show('volumes')}
          render={(r, upd) => (
            <>
              <Input size="sm" mono value={r.path} onChange={(e) => upd({ ...r, path: e.target.value })} placeholder="/data" aria-label="Path in the pod" />
              <Input size="sm" mono value={r.name} onChange={(e) => upd({ ...r, name: e.target.value })} placeholder="name (optional)" aria-label="Volume name" className="rows__sm" />
            </>
          )}
        />
      </section>

      <section className="form-section">
        <h3 className="form-section__title">Environment</h3>
        <RowsEditor
          rows={d.env}
          onChange={(v) => set('env', v)}
          blank={{ k: '', v: '' }}
          addLabel="Add variable"
          error={show('env')}
          render={(r, upd) => (
            <>
              <Input size="sm" mono value={r.k} onChange={(e) => upd({ ...r, k: e.target.value })} placeholder="NAME" aria-label="Variable name" className="rows__md" />
              <Input size="sm" mono value={r.v} onChange={(e) => upd({ ...r, v: e.target.value })} placeholder="value" aria-label="Value" />
            </>
          )}
        />
      </section>

      <Disclosure summary="Advanced" hint="Command, restart policy and secrets">
        <div className="stack">
          <div className="field">
            <span className="field__label">When it stops</span>
            <Segmented<RestartPolicy>
              label="Restart policy"
              value={d.restart}
              onChange={(v) => set('restart', v)}
              options={[
                { key: 'always', label: 'Always restart' },
                { key: 'on-failure', label: 'Restart on failure' },
                { key: 'never', label: 'Leave stopped' },
              ]}
            />
          </div>
          <div className="form-grid">
            <Field label="Command" optional hint="Overrides the image’s default command.">
              <Input mono value={d.command} onChange={(e) => set('command', e.target.value)} placeholder="node server.js" />
            </Field>
            <Field label="Working directory" optional>
              <Input mono value={d.workingDir} onChange={(e) => set('workingDir', e.target.value)} placeholder="/app" />
            </Field>
          </div>
          <div className="field">
            <span className="field__label">Secrets</span>
            <span className="field__hint" style={{ marginTop: -2 }}>
              Secrets from the Secrets page, delivered as an environment variable and/or a file in /run/cloudify/secrets.
            </span>
            <RowsEditor
              rows={d.secrets}
              onChange={(v) => set('secrets', v)}
              blank={{ name: '', env: '', file: '' }}
              addLabel="Add secret"
              error={show('secrets')}
              render={(r, upd) => (
                <>
                  <Input size="sm" mono value={r.name} onChange={(e) => upd({ ...r, name: e.target.value })} placeholder="SECRET_NAME" aria-label="Secret name" />
                  <Input size="sm" mono value={r.env ?? ''} onChange={(e) => upd({ ...r, env: e.target.value })} placeholder="ENV_VAR" aria-label="Environment variable" className="rows__md" />
                  <Input size="sm" mono value={r.file ?? ''} onChange={(e) => upd({ ...r, file: e.target.value })} placeholder="file (optional)" aria-label="File name" className="rows__md" />
                </>
              )}
            />
          </div>
        </div>
      </Disclosure>
      {d.isolation === 'container' && <AdvancedOptionsEditor value={d.advanced} onChange={(v) => set('advanced', v)} />}
    </div>
  )
}

function RowsEditor<T>({
  rows,
  onChange,
  blank,
  render,
  addLabel,
  error,
}: {
  rows: T[]
  onChange: (rows: T[]) => void
  blank: T
  render: (row: T, update: (r: T) => void) => ReactNode
  addLabel: string
  error?: string | null
}) {
  return (
    <div className="rows">
      {rows.map((r, i) => (
        <div className="rows__row" key={i}>
          {render(r, (nr) => onChange(rows.map((x, j) => (j === i ? nr : x))))}
          <Button size="sm" variant="ghost" iconOnly icon={IconTrash} aria-label="Remove" onClick={() => onChange(rows.filter((_, j) => j !== i))} />
        </div>
      ))}
      {error && <div className="field__error">{error}</div>}
      <div>
        <Button size="sm" variant="ghost" icon={IconAdd} onClick={() => onChange([...rows, { ...blank }])}>
          {addLabel}
        </Button>
      </div>
    </div>
  )
}

export function IsolationPicker({
  value,
  onChange,
  availability,
}: {
  value: Isolation
  onChange: (v: Isolation) => void
  availability?: Partial<Record<Isolation, boolean>>
}) {
  return (
    <div className="iso-picker" role="radiogroup" aria-label="Isolation">
      {(['container', 'sandbox', 'vm'] as const).map((k) => {
        const i = ISOLATION[k]
        const off = availability && availability[k] === false
        return (
          <button key={k} type="button" role="radio" aria-checked={value === k} className="iso-card" onClick={() => onChange(k)}>
            <span className="iso-card__top">
              <span className="iso-card__title">{i.label}</span>
              <span className="iso-card__tech">{i.tech}</span>
            </span>
            <span className="iso-card__desc">{i.description}</span>
            {off && <Badge tone="warning">No server supports this yet</Badge>}
          </button>
        )
      })}
    </div>
  )
}

// ---------- Template parameters ----------

export type ParamValues = Record<string, unknown>

export function initialParams(t: Template, existing?: Record<string, unknown>): ParamValues {
  const v: ParamValues = {}
  for (const p of t.params ?? []) {
    const cur = existing?.[p.key]
    if (cur !== undefined && cur !== null) v[p.key] = cur
    else if (p.type === 'list') v[p.key] = Array.isArray(p.default) ? p.default.map(String) : []
    else if (p.type === 'bool') v[p.key] = p.default === true || p.default === 'true'
    else v[p.key] = p.default ?? ''
  }
  return v
}

export function paramErrors(t: Template, v: ParamValues): Record<string, string | null> {
  const e: Record<string, string | null> = {}
  for (const p of t.params ?? []) {
    const x = v[p.key]
    if (p.required && (x === '' || x === undefined || (Array.isArray(x) && !x.length))) e[p.key] = `${p.label} is required.`
    else if (p.type === 'int' && x !== '' && x !== undefined && !Number.isInteger(Number(x))) e[p.key] = 'Enter a whole number.'
    else e[p.key] = null
  }
  return e
}

/** Values sent to the API: ints as numbers, empty strings dropped (server applies defaults). */
export function cleanParams(t: Template, v: ParamValues): ParamValues {
  const out: ParamValues = {}
  for (const p of t.params ?? []) {
    const x = v[p.key]
    if (x === '' || x === undefined) continue
    out[p.key] = p.type === 'int' ? Number(x) : x
  }
  return out
}

const VISIBLE_PARAMS = 6

export function ParamsForm({
  template,
  values,
  onChange,
  submitted,
}: {
  template: Template
  values: ParamValues
  onChange: (v: ParamValues) => void
  submitted: boolean
}) {
  const errs = paramErrors(template, values)
  const params = template.params ?? []
  // Required fields always show; the rest after the first few go under "More options".
  const primary = params.filter((p, i) => i < VISIBLE_PARAMS || p.required)
  const extra = params.filter((p) => !primary.includes(p))
  const field = (p: TemplateParam) => (
    <ParamField key={p.key} p={p} value={values[p.key]} onChange={(x) => onChange({ ...values, [p.key]: x })} error={submitted ? errs[p.key] : null} />
  )
  return (
    <div className="stack">
      {primary.map(field)}
      {extra.length > 0 && (
        <Disclosure summary="More options" hint={`${extra.length} more`}>
          <div className="stack">{extra.map(field)}</div>
        </Disclosure>
      )}
    </div>
  )
}

function ParamField({ p, value, onChange, error }: { p: TemplateParam; value: unknown; onChange: (v: unknown) => void; error: string | null }) {
  switch (p.type) {
    case 'bool':
      return (
        <div className="field">
          <Switch checked={value === true} onChange={onChange} label={p.label} description={p.help} />
        </div>
      )
    case 'enum': {
      const opts = p.options ?? []
      const segmented = opts.length <= 4 && opts.every((o) => o.length <= 12)
      return (
        <Field label={p.label} hint={p.help} error={error}>
          {segmented ? (
            <Segmented label={p.label} value={String(value)} onChange={onChange} options={opts.map((o) => ({ key: o, label: prettyOption(o) }))} />
          ) : (
            <Select value={String(value ?? '')} onChange={(e) => onChange(e.target.value)}>
              {opts.map((o) => (
                <option key={o} value={o}>
                  {prettyOption(o)}
                </option>
              ))}
            </Select>
          )}
        </Field>
      )
    }
    case 'list':
      return (
        <Field label={p.label} hint={p.help ? `${p.help.replace(/[.!?]?\s*$/, '.')} Press Enter or comma to add.` : 'Press Enter or comma to add.'} error={error} optional={!p.required}>
          <TagInput value={Array.isArray(value) ? (value as string[]) : []} onChange={onChange} placeholder="Type and press Enter" />
        </Field>
      )
    case 'int':
      return (
        <Field label={p.label} hint={p.help} error={error} optional={!p.required && p.default === undefined}>
          <Input type="number" value={String(value ?? '')} onChange={(e) => onChange(e.target.value)} className="input--narrow" />
        </Field>
      )
    default:
      return (
        <Field label={p.label} hint={p.help} error={error} optional={!p.required && !p.default}>
          <Input value={String(value ?? '')} onChange={(e) => onChange(e.target.value)} autoComplete="off" spellCheck={false} />
        </Field>
      )
  }
}

/** "NEOFORGE" → "NeoForge"-ish display without changing the value. */
export function prettyOption(o: string): string {
  const known: Record<string, string> = { NEOFORGE: 'NeoForge', PAPER: 'Paper', VANILLA: 'Vanilla', FABRIC: 'Fabric', FORGE: 'Forge', QUILT: 'Quilt', PURPUR: 'Purpur' }
  if (known[o]) return known[o]
  return o.length > 1 ? o[0].toUpperCase() + o.slice(1) : o
}
