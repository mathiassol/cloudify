import { useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Badge, Button, Callout, Checkbox, Field, Input, PageHeader, Panel, PasswordInput, Segmented, Select, Switch, Textarea } from '../components'
import { IconCheck, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { formatBytes, useNodes } from '../lib/pods'

type Tab = 'docker' | 'panel' | 'egg' | 'platform'

interface Job {
  id: string
  kind: string
  state: 'running' | 'done' | 'failed'
  error?: string
  pods?: string[]
  steps: { name: string; state: string; message?: string }[]
}

/** Migrate: bring Docker containers, game servers and other platforms' apps over. */
export function Migrate() {
  const [tab, setTab] = useState<Tab>('docker')
  return (
    <>
      <PageHeader title="Migrate" description="Bring what you already run elsewhere: Docker containers, game servers from Pterodactyl or Pelican, and apps from Coolify, Dokploy, CapRover or Portainer." />
      <div className="stack" style={{ ['--gap' as string]: '20px' }}>
        <Segmented<Tab>
          label="Source"
          value={tab}
          onChange={setTab}
          options={[
            { key: 'docker', label: 'Docker' },
            { key: 'panel', label: 'Game panel' },
            { key: 'egg', label: 'Egg' },
            { key: 'platform', label: 'Other platform' },
          ]}
        />
        {tab === 'docker' ? <DockerTab /> : tab === 'panel' ? <PanelTab /> : tab === 'egg' ? <EggTab /> : <PlatformTab />}
      </div>
    </>
  )
}

/** Shows an import's progress until it finishes. */
function JobProgress({ id }: { id: string }) {
  const q = useQuery({
    queryKey: ['migrate', 'job', id],
    queryFn: () => api<{ job: Job }>(`/migrate/jobs/${id}`).then((r) => r.job),
    refetchInterval: (q) => (q.state.data?.state === 'running' ? 2000 : false),
  })
  const j = q.data
  if (!j) return null
  return (
    <Panel title={j.state === 'running' ? 'Importing…' : j.state === 'done' ? 'Imported' : 'Import finished with problems'}>
      <ul className="plain-list" style={{ fontSize: 13.5 }}>
        {j.steps.map((s) => (
          <li key={s.name} className="row" style={{ ['--gap' as string]: '8px' }}>
            <Badge tone={s.state === 'done' ? 'success' : s.state === 'failed' ? 'danger' : 'neutral'}>{s.state}</Badge>
            <span>
              {s.name}
              {s.message && <span className="muted"> · {s.message}</span>}
            </span>
          </li>
        ))}
      </ul>
      {!!j.pods?.length && (
        <p style={{ marginBottom: 0 }}>
          New pods:{' '}
          {j.pods.map((p, i) => (
            <span key={p}>
              {i > 0 && ', '}
              <Link to={`/pods/${encodeURIComponent(p)}`}>{p}</Link>
            </span>
          ))}
        </p>
      )}
    </Panel>
  )
}

function NodeSelect({ id, value, onChange }: { id?: string; value: string; onChange: (v: string) => void }) {
  const nodes = useNodes()
  return (
    <Select id={id} value={value} onChange={(e) => onChange(e.target.value)}>
      <option value="">This server</option>
      {(nodes.data ?? []).map((n) => (
        <option key={n.id} value={n.id}>
          {n.name}
        </option>
      ))}
    </Select>
  )
}

// ---- Docker ----

interface DockerPlan {
  id: string
  name: string
  pod: string
  image: string
  running: boolean
  project?: string
  copies: { from: string; volume: string; size: number }[]
  publish: { port: number; public: number; protocol: string }[]
  notes: string[]
}

function DockerTab() {
  const [node, setNode] = useState('')
  const [picked, setPicked] = useState<Record<string, string>>({})
  const [domain, setDomain] = useState('')
  const [keep, setKeep] = useState(false)
  const [job, setJob] = useState<string | null>(null)
  const scan = useQuery({
    queryKey: ['migrate', 'docker', node],
    queryFn: () => api<{ containers: DockerPlan[] }>(`/migrate/docker?node=${encodeURIComponent(node)}`, { quiet: true }).then((r) => r.containers),
    retry: false,
  })
  const adopt = useMutation({
    mutationFn: () =>
      api<{ job: Job }>('/migrate/docker/adopt', {
        method: 'POST',
        body: { node, domain: domain.trim(), keepDocker: keep, containers: Object.entries(picked).map(([id, pod]) => ({ id, pod })) },
      }),
    onSuccess: (r) => setJob(r.job.id),
  })
  return (
    <>
      <Panel title="Docker containers" description="On a server that already runs Docker: its containers become pods with their data, and stop running in Docker.">
        <div className="stack">
          <Field label="Server">
            <NodeSelect value={node} onChange={(v) => (setNode(v), setPicked({}))} />
          </Field>
          {scan.isError ? (
            <Callout tone="neutral" icon={IconWarning}>
              {errorMessage(scan.error)}
            </Callout>
          ) : scan.data?.length === 0 ? (
            <p className="muted">No Docker containers on that server.</p>
          ) : (
            <ul className="plain-list">
              {(scan.data ?? []).map((c) => (
                <li key={c.id} className="stack" style={{ ['--gap' as string]: '4px', padding: '8px 0', borderBottom: '1px solid var(--hairline)' }}>
                  <div className="row" style={{ ['--gap' as string]: '10px', flexWrap: 'wrap' }}>
                    <Checkbox
                      checked={c.id in picked}
                      onChange={(v) =>
                        setPicked((p) => {
                          const n = { ...p }
                          if (v) n[c.id] = c.pod
                          else delete n[c.id]
                          return n
                        })
                      }
                      label={
                        <span>
                          <strong>{c.name}</strong> <span className="muted mono">{c.image}</span> {c.running ? <Badge tone="success">running</Badge> : <Badge>stopped</Badge>}{' '}
                          {c.project && <Badge>{c.project}</Badge>}
                        </span>
                      }
                    />
                    {c.id in picked && (
                      <Input size="sm" mono value={picked[c.id]} onChange={(e) => setPicked((p) => ({ ...p, [c.id]: e.target.value }))} aria-label="Pod name" style={{ maxWidth: 220 }} />
                    )}
                  </div>
                  <span className="muted" style={{ fontSize: 12.5, paddingLeft: 28 }}>
                    {c.copies.length ? `Data: ${c.copies.map((x) => `${x.from} (${formatBytes(x.size)})`).join(', ')}` : 'No data to copy'}
                    {c.publish.length > 0 && ` · Ports ${c.publish.map((p) => `${p.public}→${p.port}`).join(', ')}`}
                  </span>
                  {c.notes.map((n) => (
                    <span key={n} className="muted" style={{ fontSize: 12.5, paddingLeft: 28 }}>
                      Note: {n}
                    </span>
                  ))}
                </li>
              ))}
            </ul>
          )}
          {Object.keys(picked).length > 0 && (
            <>
              <Field label="Publish their ports under" optional hint="Ports Docker published become <pod>.<domain> on the same public ports.">
                <Input mono value={domain} onChange={(e) => setDomain(e.target.value)} placeholder="example.dev" />
              </Field>
              <Switch checked={keep} onChange={setKeep} label="Leave them running in Docker" description="Their data is then copied while in use; stop them yourself before switching over." />
              {adopt.isError && (
                <Callout tone="danger" icon={IconWarning}>
                  {errorMessage(adopt.error)}
                </Callout>
              )}
              <div>
                <Button variant="primary" loading={adopt.isPending} onClick={() => adopt.mutate()}>
                  Adopt {Object.keys(picked).length} container{Object.keys(picked).length === 1 ? '' : 's'}
                </Button>
              </div>
            </>
          )}
        </div>
      </Panel>
      {job && <JobProgress id={job} />}
    </>
  )
}

// ---- Pterodactyl / Pelican ----

interface PteroPlan {
  id: number
  name: string
  pod: string
  egg: string
  port: number
  memoryMB: number
  notes: string[]
}

function PanelTab() {
  const [url, setUrl] = useState('')
  const [appKey, setAppKey] = useState('')
  const [clientKey, setClientKey] = useState('')
  const [node, setNode] = useState('')
  const [picked, setPicked] = useState<Record<number, string>>({})
  const [stopSource, setStopSource] = useState(true)
  const [start, setStart] = useState(true)
  const [job, setJob] = useState<string | null>(null)
  const scan = useMutation({
    mutationFn: () => api<{ servers: PteroPlan[] }>('/migrate/pterodactyl/scan', { method: 'POST', body: { url: url.trim(), appKey } }).then((r) => r.servers),
  })
  const imp = useMutation({
    mutationFn: () =>
      api<{ job: Job }>('/migrate/pterodactyl/import', {
        method: 'POST',
        body: { url: url.trim(), appKey, clientKey, node, copyFiles: true, stopSource, start, servers: Object.entries(picked).map(([id, pod]) => ({ id: Number(id), pod })) },
      }),
    onSuccess: (r) => setJob(r.job.id),
  })
  return (
    <>
      <Panel title="Pterodactyl or Pelican panel" description="Servers come over with their egg's settings and their files. The panel and its nodes are not changed, except that servers are stopped while their files are copied.">
        <div className="stack">
          <Field label="Panel address">
            <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://panel.example.com" />
          </Field>
          <div className="form-grid">
            <Field label="Application API key" hint="Admin → Application API, with read access to servers and nests/eggs.">
              <PasswordInput value={appKey} onChange={(e) => setAppKey(e.target.value)} placeholder="ptla_…" autoComplete="off" />
            </Field>
            <Field label="Client API key" hint="Account → API credentials of a user who can open the servers (for their files).">
              <PasswordInput value={clientKey} onChange={(e) => setClientKey(e.target.value)} placeholder="ptlc_…" autoComplete="off" />
            </Field>
          </div>
          <div>
            <Button loading={scan.isPending} disabled={!url.trim() || !appKey} onClick={() => scan.mutate()}>
              Find servers
            </Button>
          </div>
          {scan.isError && (
            <Callout tone="danger" icon={IconWarning}>
              {errorMessage(scan.error)}
            </Callout>
          )}
          {scan.data && (
            <ul className="plain-list">
              {scan.data.map((s) => (
                <li key={s.id} className="stack" style={{ ['--gap' as string]: '4px', padding: '8px 0', borderBottom: '1px solid var(--hairline)' }}>
                  <div className="row" style={{ ['--gap' as string]: '10px', flexWrap: 'wrap' }}>
                    <Checkbox
                      checked={s.id in picked}
                      onChange={(v) =>
                        setPicked((p) => {
                          const n = { ...p }
                          if (v) n[s.id] = s.pod
                          else delete n[s.id]
                          return n
                        })
                      }
                      label={
                        <span>
                          <strong>{s.name}</strong> <span className="muted">· {s.egg || 'unknown egg'} · port {s.port} · {s.memoryMB} MB</span>
                        </span>
                      }
                    />
                    {s.id in picked && <Input size="sm" mono value={picked[s.id]} onChange={(e) => setPicked((p) => ({ ...p, [s.id]: e.target.value }))} aria-label="Pod name" style={{ maxWidth: 220 }} />}
                  </div>
                  {s.notes.map((n) => (
                    <span key={n} className="muted" style={{ fontSize: 12.5, paddingLeft: 28 }}>
                      Note: {n}
                    </span>
                  ))}
                </li>
              ))}
            </ul>
          )}
          {Object.keys(picked).length > 0 && (
            <>
              <Field label="Put them on">
                <NodeSelect value={node} onChange={setNode} />
              </Field>
              <Switch checked={stopSource} onChange={setStopSource} label="Stop each server on the panel while copying" description="Recommended: the world files do not change mid-copy." />
              <Switch checked={start} onChange={setStart} label="Start them here when copied" />
              {imp.isError && (
                <Callout tone="danger" icon={IconWarning}>
                  {errorMessage(imp.error)}
                </Callout>
              )}
              <div>
                <Button variant="primary" loading={imp.isPending} disabled={!clientKey} onClick={() => imp.mutate()}>
                  Import {Object.keys(picked).length} server{Object.keys(picked).length === 1 ? '' : 's'}
                </Button>
              </div>
            </>
          )}
        </div>
      </Panel>
      {job && <JobProgress id={job} />}
    </>
  )
}

// ---- Egg ----

function EggTab() {
  const [src, setSrc] = useState('')
  const save = useMutation({
    mutationFn: () => {
      const s = src.trim()
      return api<{ template: { id: string; name: string } }>('/migrate/eggs', { method: 'POST', body: s.startsWith('https://') ? { url: s } : { egg: s } })
    },
  })
  return (
    <Panel
      title="Pterodactyl or Pelican egg"
      description="Eggs are server templates for hundreds of games. Paste an egg's address (for example from github.com/pelican-eggs) or its JSON. It becomes a template you deploy like any other."
    >
      <div className="stack">
        <Textarea className="mono" rows={6} value={src} onChange={(e) => setSrc(e.target.value)} placeholder="https://raw.githubusercontent.com/pelican-eggs/minecraft/main/java/paper/egg-paper.json" />
        {save.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(save.error)}
          </Callout>
        )}
        {save.data && (
          <Callout tone="success" icon={IconCheck} title={`${save.data.template.name} is ready`}>
            <Link to={`/deploy?template=${encodeURIComponent(save.data.template.id)}`}>Deploy a server from it</Link>
          </Callout>
        )}
        <div>
          <Button variant="primary" loading={save.isPending} disabled={!src.trim()} onClick={() => save.mutate()}>
            Import egg
          </Button>
        </div>
      </div>
    </Panel>
  )
}

// ---- Other platforms ----

interface PlatformApp {
  id: string
  name: string
  kind: 'compose' | 'image' | 'git' | 'database' | 'unsupported'
  project: string
  environment: string
  domains?: { host: string }[]
  clean: boolean
  notes: string[]
}

const PLATFORMS = [
  { key: 'coolify', label: 'Coolify', token: 'API token', hint: 'Keys & Tokens → API tokens (read access, with "view sensitive data" for passwords).' },
  { key: 'dokploy', label: 'Dokploy', token: 'API key', hint: 'Settings → Profile → API/CLI → Generate API key.' },
  { key: 'caprover', label: 'CapRover', token: 'Password', hint: 'The password you sign in to CapRover with.' },
  { key: 'portainer', label: 'Portainer', token: 'Access token', hint: 'My account → Access tokens → Add access token.' },
]

const KIND: Record<PlatformApp['kind'], string> = { compose: 'compose stack', image: 'pod', git: 'Git deploy', database: 'database pod', unsupported: 'not imported' }

function PlatformTab() {
  const [platform, setPlatform] = useState('coolify')
  const [url, setUrl] = useState('')
  const [token, setToken] = useState('')
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [domains, setDomains] = useState(true)
  const pf = PLATFORMS.find((p) => p.key === platform)!
  const body = () => ({ platform, url: url.trim(), token })
  const scan = useMutation({ mutationFn: () => api<{ apps: PlatformApp[] }>('/migrate/platform/scan', { method: 'POST', body: body() }).then((r) => r.apps) })
  const imp = useMutation({
    mutationFn: () =>
      api<{ results: { id: string; name: string; ok: boolean; did?: string; error?: string }[] }>('/migrate/platform/import', {
        method: 'POST',
        body: { ...body(), apps: [...picked], domains },
      }),
  })
  return (
    <Panel title="Another platform" description="Apps, compose stacks and databases come over with their settings and domains. Data stays where it is: on that server, adopt the Docker containers (Docker tab) to bring it.">
      <div className="stack">
        <div className="form-grid">
          <Field label="Platform">
            <Select value={platform} onChange={(e) => (setPlatform(e.target.value), scan.reset(), setPicked(new Set()))}>
              {PLATFORMS.map((p) => (
                <option key={p.key} value={p.key}>
                  {p.label}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="Address">
            <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder={`https://${platform}.example.com`} />
          </Field>
        </div>
        <Field label={pf.token} hint={pf.hint}>
          <PasswordInput value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" />
        </Field>
        <div>
          <Button loading={scan.isPending} disabled={!url.trim() || !token} onClick={() => scan.mutate()}>
            Find apps
          </Button>
        </div>
        {scan.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(scan.error)}
          </Callout>
        )}
        {scan.data && (
          <ul className="plain-list">
            {scan.data.map((a) => (
              <li key={a.id} className="stack" style={{ ['--gap' as string]: '4px', padding: '8px 0', borderBottom: '1px solid var(--hairline)' }}>
                <Checkbox
                  checked={picked.has(a.id)}
                  disabled={a.kind === 'unsupported'}
                  onChange={(v) =>
                    setPicked((p) => {
                      const n = new Set(p)
                      if (v) n.add(a.id)
                      else n.delete(a.id)
                      return n
                    })
                  }
                  label={
                    <span>
                      <strong>{a.name}</strong> <span className="muted">→ {KIND[a.kind]} in {a.project}/{a.environment}</span>{' '}
                      {a.clean ? <Badge tone="success">maps cleanly</Badge> : <Badge tone="warning">see notes</Badge>}
                      {!!a.domains?.length && <span className="muted mono"> {a.domains.map((d) => d.host).join(', ')}</span>}
                    </span>
                  }
                />
                {a.notes.map((n) => (
                  <span key={n} className="muted" style={{ fontSize: 12.5, paddingLeft: 28 }}>
                    Note: {n}
                  </span>
                ))}
              </li>
            ))}
          </ul>
        )}
        {picked.size > 0 && (
          <>
            <Switch checked={domains} onChange={setDomains} label="Publish their domains here" description="Endpoints for the apps' domains. Point DNS at Cloudify when you switch over." />
            <div>
              <Button variant="primary" loading={imp.isPending} onClick={() => imp.mutate()}>
                Import {picked.size} app{picked.size === 1 ? '' : 's'}
              </Button>
            </div>
          </>
        )}
        {imp.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(imp.error)}
          </Callout>
        )}
        {imp.data && (
          <ul className="plain-list" style={{ fontSize: 13.5 }}>
            {imp.data.results.map((r) => (
              <li key={r.id}>
                <Badge tone={r.ok ? 'success' : 'danger'}>{r.ok ? 'imported' : 'failed'}</Badge> {r.name}: <span className="muted">{r.ok ? r.did : r.error}</span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </Panel>
  )
}
