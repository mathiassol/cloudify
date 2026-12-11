import { useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  CopyField,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  PasswordInput,
  Select,
  Table,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import { IconAdd, IconCheck, IconCloud, IconKeySquare, IconMore, IconRestart, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatDateTime, relativeTime } from '../../lib/format'
import { formatBytes, useNodes } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import {
  bk,
  DEST_TYPES,
  destTypeLabel,
  scheduleLabel,
  type BackupSnapshot,
  type BackupsOverview,
  type Destination,
  type DestinationType,
  type PlanView,
} from '../../lib/backups'
import { RunsTable, RunStatusBadge } from './bits'
import { RecoveryPanel } from './RecoveryPanel'

/** Settings → Backups: destinations, every pod's plan, and recent activity. */
export function BackupsTab() {
  // Recovery keys and recovery files carry the cluster keys: owner only.
  const owner = useAuthz().owner
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [adding, setAdding] = useState(false)
  const [keyFor, setKeyFor] = useState<Destination | null>(null)
  const [pending, setPending] = useState<Destination | null>(null)
  const [restoreFrom, setRestoreFrom] = useState<Destination | null>(null)
  const q = useQuery({
    queryKey: bk.overview,
    queryFn: () => api<BackupsOverview>('/backups'),
    refetchInterval: (query) => (query.state.data?.runs.some((r) => r.status === 'running') ? 4000 : 20000),
  })
  const refresh = () => qc.invalidateQueries({ queryKey: bk.overview })
  const dests = q.data?.destinations ?? []
  const destName = (id: string) => dests.find((d) => d.id === id)?.name ?? 'removed'

  const check = useMutation({
    mutationFn: (d: Destination) => api<{ ok: boolean; error?: string }>(`/backups/destinations/${encodeURIComponent(d.id)}/check`, { method: 'POST' }),
    onSuccess: (r, d) => {
      refresh()
      if (r.ok) toast.success(`${d.name} is working`, 'Connected, and the stored data checks out.')
      else toast.error(new Error(r.error ?? 'Check failed'), `${d.name} has a problem`)
    },
    onError: (e) => toast.error(e, 'Check failed'),
  })
  const storeState = useMutation({
    mutationFn: (d: Destination) => api(`/backups/destinations/${encodeURIComponent(d.id)}/cluster-state`, { method: 'POST' }),
    onSuccess: (_, d) => {
      refresh()
      toast.success('Recovery file stored', `The cluster can be rebuilt from ${d.name}.`)
    },
    onError: (e) => toast.error(e, 'Could not store the recovery file'),
  })
  const toggleState = useMutation({
    mutationFn: (d: Destination) => api(`/backups/destinations/${encodeURIComponent(d.id)}`, { method: 'PATCH', body: { clusterState: d.clusterState === false } }),
    onSuccess: refresh,
    onError: (e) => toast.error(e, 'Could not change the setting'),
  })
  const remove = (d: Destination) =>
    confirm({
      title: `Remove ${d.name}?`,
      description:
        d.pods > 0
          ? `${d.pods} pod${d.pods === 1 ? '' : 's'} back up here; their plans are removed too. The backups already stored there are kept.`
          : 'Backups already stored there are kept; you can reconnect with the recovery key.',
      confirmLabel: 'Remove destination',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/backups/destinations/${encodeURIComponent(d.id)}?force=true`, { method: 'DELETE' })
        refresh()
      },
    })

  const destCols: Column<Destination>[] = [
    {
      key: 'name',
      header: 'Destination',
      primary: true,
      render: (d) => (
        <div style={{ minWidth: 0 }}>
          <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
            <span style={{ fontWeight: 550 }} className="truncate">
              {d.name}
            </span>
            <Badge>{destTypeLabel(d.type)}</Badge>
          </div>
          <div className="muted mono truncate" style={{ fontSize: 12 }} title={d.location}>
            {d.location}
          </div>
        </div>
      ),
    },
    { key: 'pods', header: 'Pods', render: (d) => <span className="tnum">{d.pods}</span> },
    {
      key: 'size',
      header: 'Stored',
      hideOnMobile: true,
      render: (d) => <span className="tnum muted">{d.status.size ? formatBytes(d.status.size) : '–'}</span>,
    },
    {
      key: 'status',
      header: 'Status',
      render: (d) =>
        !d.ready ? (
          <button type="button" className="link-btn" onClick={() => setPending(d)}>
            <Badge tone="warning">Not connected</Badge>
          </button>
        ) : d.status.error ? (
          <span className="field__error" style={{ fontSize: 13 }} title={d.status.error}>
            {d.status.error.length > 70 ? d.status.error.slice(0, 70) + '…' : d.status.error}
          </span>
        ) : (
          <span className="muted" style={{ fontSize: 13 }}>
            <Badge tone="success">Working</Badge>
            {d.status.checkedAt && <> · checked {relativeTime(d.status.checkedAt).toLowerCase()}</>}
          </span>
        ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (d) => (
        <div className="row" style={{ ['--gap' as string]: '4px', flexWrap: 'nowrap' }}>
          <Button size="sm" variant="ghost" loading={check.isPending && check.variables?.id === d.id} onClick={() => check.mutate(d)}>
            Check
          </Button>
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${d.name}`} />}
            items={[
              ...(owner ? [{ label: 'Recovery key…', icon: IconKeySquare, onSelect: () => setKeyFor(d) }] : []),
              ...(!owner
                ? []
                : d.clusterState !== false
                ? [
                    { label: 'Store recovery file now', icon: IconCloud, onSelect: () => storeState.mutate(d) },
                    { label: 'Stop storing recovery files here', icon: IconCloud, onSelect: () => toggleState.mutate(d) },
                  ]
                : [{ label: 'Store daily recovery files here', icon: IconCloud, onSelect: () => toggleState.mutate(d) }]),
              { label: 'Restore from here…', icon: IconRestart, onSelect: () => setRestoreFrom(d) },
              { label: 'Remove', icon: IconTrash, danger: true, onSelect: () => remove(d) },
            ]}
          />
        </div>
      ),
    },
  ]

  const planCols: Column<PlanView>[] = [
    {
      key: 'pod',
      header: 'Pod',
      primary: true,
      render: (p) => (
        <div style={{ minWidth: 0 }}>
          {p.podExists ? (
            <Link to={`/pods/${encodeURIComponent(p.pod)}?tab=backups`} style={{ fontWeight: 550 }}>
              {p.pod}
            </Link>
          ) : (
            <span style={{ fontWeight: 550 }}>
              {p.pod} <Badge>Deleted</Badge>
            </span>
          )}
          <div className="muted" style={{ fontSize: 12.5 }}>
            {destName(p.destination)} · {scheduleLabel(p)}
            {p.app && ` · ${p.app}`}
          </div>
        </div>
      ),
    },
    {
      key: 'last',
      header: 'Last backup',
      render: (p) =>
        p.lastRun ? (
          <span className="row" style={{ ['--gap' as string]: '6px', flexWrap: 'nowrap' }}>
            <RunStatusBadge run={p.lastRun} />
            <span className="muted" style={{ fontSize: 13 }} title={formatDateTime(p.lastRun.startedAt)}>
              {relativeTime(p.lastRun.startedAt)}
            </span>
          </span>
        ) : (
          <span className="muted">Not yet</span>
        ),
    },
    {
      key: 'size',
      header: 'Size',
      hideOnMobile: true,
      render: (p) => <span className="tnum muted">{p.lastOk?.bytes ? formatBytes(p.lastOk.bytes) : '–'}</span>,
    },
    {
      key: 'next',
      header: 'Next',
      hideOnMobile: true,
      render: (p) => <span className="muted">{p.enabled && p.nextAt ? relativeTime(p.nextAt) : '–'}</span>,
    },
    {
      key: 'verified',
      header: 'Restore tested',
      hideOnMobile: true,
      render: (p) =>
        p.lastVerify ? (
          <span className="row" style={{ ['--gap' as string]: '6px', flexWrap: 'nowrap' }}>
            <RunStatusBadge run={p.lastVerify} />
            <span className="muted" style={{ fontSize: 13 }}>
              {relativeTime(p.lastVerify.startedAt)}
            </span>
          </span>
        ) : (
          <span className="muted">{p.verify ? 'Weekly, not yet' : 'Off'}</span>
        ),
    },
  ]

  return (
    <div className="stack" style={{ ['--gap' as string]: '24px' }}>
      <Panel
        flush
        title="Backup destinations"
        description="Where pods are backed up to. Backups are encrypted on the server before they leave it, and only changed data is uploaded."
        actions={
          <Button size="sm" icon={IconAdd} onClick={() => setAdding(true)}>
            Add destination
          </Button>
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load backups" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Backup destinations"
            columns={destCols}
            rows={q.data?.destinations}
            loading={q.isPending}
            rowKey={(d) => d.id}
            empty={
              <EmptyState
                compact
                icon={IconCloud}
                title="No destinations yet"
                description="Add S3-compatible storage (Backblaze B2, Cloudflare R2, AWS, Wasabi, MinIO…), an SFTP account such as a Hetzner Storage Box, or a mounted folder."
                actions={
                  <Button icon={IconAdd} onClick={() => setAdding(true)}>
                    Add destination
                  </Button>
                }
              />
            }
          />
        )}
      </Panel>
      <Panel flush title="Backed-up pods" description="Turn on backups for a pod in its Backups tab.">
        <Table
          caption="Backed-up pods"
          columns={planCols}
          rows={q.data?.plans}
          loading={q.isPending}
          rowKey={(p) => p.pod}
          empty={
            <EmptyState
              compact
              icon={IconCloud}
              title="No pods are backed up"
              description={dests.length ? 'Open a pod and choose Backups to set a schedule.' : 'Add a destination first, then choose a schedule in a pod’s Backups tab.'}
            />
          }
        />
      </Panel>
      {q.data && <RecoveryPanel destinations={dests} />}
      <Panel flush title="Recent activity" description="Backups, restores and test restores across the cluster.">
        <RunsTable runs={q.data?.runs} loading={q.isPending} showPod />
      </Panel>
      {adding && (
        <DestinationDialog
          onClose={() => setAdding(false)}
          onCreated={(d) => {
            setAdding(false)
            refresh()
            if (!d.ready) setPending(d)
            else if (owner) setKeyFor(d)
          }}
        />
      )}
      {pending && <ConnectDialog dest={pending} onClose={() => setPending(null)} onConnected={(d) => (setPending(null), refresh(), owner && setKeyFor(d))} />}
      {keyFor && <RecoveryKeyDialog dest={keyFor} onClose={() => setKeyFor(null)} />}
      {restoreFrom && <RestoreAnyDialog dest={restoreFrom} onClose={() => setRestoreFrom(null)} />}
      {confirmNode}
    </div>
  )
}

function DestinationDialog({ onClose, onCreated }: { onClose: () => void; onCreated: (d: Destination) => void }) {
  const owner = useAuthz().owner
  const [type, setType] = useState<DestinationType>('s3')
  const [f, setF] = useState<Record<string, string>>({})
  const [existing, setExisting] = useState(false)
  const set = (k: string, v: string) => setF((s) => ({ ...s, [k]: v }))
  const save = useMutation({
    mutationFn: () =>
      api<{ destination: Destination; ready: boolean; error?: string }>('/backups/destinations', {
        method: 'POST',
        body: { ...f, name: (f.name ?? '').trim(), type, port: f.port ? Number(f.port) : 0, password: existing ? f.password : '', clusterState: owner },
      }),
    onSuccess: (r) => onCreated(r.destination),
  })
  const hint = DEST_TYPES.find((t) => t.key === type)?.hint

  return (
    <Dialog
      open
      wide
      onClose={() => !save.isPending && onClose()}
      dismissible={!save.isPending}
      title="Add backup destination"
      onSubmit={() => save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending}>
            {type === 'sftp' ? 'Continue' : 'Connect'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {save.isError && (
          <Callout tone="danger" icon={IconWarning} title="Could not connect">
            {errorMessage(save.error)}
          </Callout>
        )}
        <Field label="Type">
          <Select value={type} onChange={(e) => setType(e.target.value as DestinationType)}>
            {DEST_TYPES.map((t) => (
              <option key={t.key} value={t.key}>
                {t.label}
              </option>
            ))}
          </Select>
        </Field>
        {hint && (
          <div className="muted" style={{ fontSize: 13, marginTop: -6 }}>
            {hint}
          </div>
        )}
        <Field label="Name">
          <Input value={f.name ?? ''} onChange={(e) => set('name', e.target.value)} placeholder={type === 's3' ? 'backblaze' : type === 'sftp' ? 'storage-box' : 'nas'} required />
        </Field>
        {type === 's3' && (
          <>
            <Field label="Endpoint" hint="Your provider’s S3 endpoint. Leave empty for AWS.">
              <Input mono value={f.endpoint ?? ''} onChange={(e) => set('endpoint', e.target.value)} placeholder="https://s3.eu-central-003.backblazeb2.com" />
            </Field>
            <div className="form-grid">
              <Field label="Bucket" hint="Created if it does not exist and the key allows it.">
                <Input mono value={f.bucket ?? ''} onChange={(e) => set('bucket', e.target.value)} required />
              </Field>
              <Field label="Folder in the bucket" optional>
                <Input mono value={f.path ?? ''} onChange={(e) => set('path', e.target.value)} placeholder="cloudify" />
              </Field>
            </div>
            <div className="form-grid">
              <Field label="Access key ID">
                <Input mono value={f.accessKey ?? ''} onChange={(e) => set('accessKey', e.target.value)} autoComplete="off" required />
              </Field>
              <Field label="Secret access key">
                <PasswordInput value={f.secretKey ?? ''} onChange={(e) => set('secretKey', e.target.value)} autoComplete="new-password" required />
              </Field>
            </div>
            <Field label="Region" optional hint="Only if your provider asks for one (AWS: the bucket’s region, R2: auto).">
              <Input mono value={f.region ?? ''} onChange={(e) => set('region', e.target.value)} className="input--narrow" />
            </Field>
          </>
        )}
        {type === 'sftp' && (
          <>
            <div className="form-grid">
              <Field label="Host">
                <Input mono value={f.host ?? ''} onChange={(e) => set('host', e.target.value)} placeholder="u123456.your-storagebox.de" required />
              </Field>
              <Field label="Port" optional hint="Hetzner Storage Box: 23">
                <Input mono value={f.port ?? ''} onChange={(e) => set('port', e.target.value)} placeholder="22" className="input--narrow" />
              </Field>
            </div>
            <div className="form-grid">
              <Field label="User">
                <Input mono value={f.user ?? ''} onChange={(e) => set('user', e.target.value)} required />
              </Field>
              <Field label="Folder" optional>
                <Input mono value={f.path ?? ''} onChange={(e) => set('path', e.target.value)} placeholder="cloudify-backups" />
              </Field>
            </div>
          </>
        )}
        {type === 'local' && (
          <Field label="Folder" hint="An absolute path on the servers, e.g. a mounted disk or NFS share.">
            <Input mono value={f.path ?? ''} onChange={(e) => set('path', e.target.value)} placeholder="/mnt/backups/cloudify" required />
          </Field>
        )}
        {owner && (
        <label className="row" style={{ ['--gap' as string]: '8px', fontSize: 13.5 }}>
          <input type="checkbox" checked={existing} onChange={(e) => setExisting(e.target.checked)} />
          This location already holds Cloudify backups (reconnect with a recovery key)
        </label>
        )}
        {existing && (
          <Field label="Recovery key" hint="Shown when the destination was first added (Recovery key…). Without it the old backups cannot be read.">
            <PasswordInput value={f.password ?? ''} onChange={(e) => set('password', e.target.value)} autoComplete="off" required />
          </Field>
        )}
      </div>
    </Dialog>
  )
}

/** SFTP destinations need Cloudify's key installed before they connect. */
function ConnectDialog({ dest, onClose, onConnected }: { dest: Destination; onClose: () => void; onConnected: (d: Destination) => void }) {
  const check = useMutation({
    mutationFn: () => api<{ ok: boolean; error?: string; destination: Destination }>(`/backups/destinations/${encodeURIComponent(dest.id)}/check`, { method: 'POST' }),
    onSuccess: (r) => r.ok && onConnected(r.destination),
  })
  const err = check.data && !check.data.ok ? check.data.error : check.isError ? errorMessage(check.error) : dest.status.error
  const storageBox = /your-storagebox\.de$/.test(dest.host ?? '')
  return (
    <Dialog
      open
      wide
      onClose={onClose}
      title={`Connect ${dest.name}`}
      description={`Add this key to ${dest.user}@${dest.host}, then check the connection.`}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Later
          </Button>
          <Button variant="primary" icon={IconCheck} loading={check.isPending} onClick={() => check.mutate()}>
            Check connection
          </Button>
        </>
      }
    >
      <div className="stack">
        {dest.publicKey && <CopyField value={dest.publicKey} wrap />}
        <div className="muted" style={{ fontSize: 13 }}>
          {storageBox ? (
            <>
              Hetzner Storage Box: turn on SSH support for the box, then run{' '}
              <span className="mono">
                echo '&lt;key&gt;' | ssh -p23 {dest.user}@{dest.host} install-ssh-key
              </span>
              , or add the key under the box’s SSH keys in the Hetzner console.
            </>
          ) : (
            <>
              Append it to <span className="mono">~/.ssh/authorized_keys</span> of {dest.user} on {dest.host}.
            </>
          )}
        </div>
        {err && (
          <Callout tone="warning" icon={IconWarning} title="Not connected yet">
            {err}
          </Callout>
        )}
      </div>
    </Dialog>
  )
}

function RecoveryKeyDialog({ dest, onClose }: { dest: Destination; onClose: () => void }) {
  const [shown, setShown] = useState<{ recoveryKey: string; repository: string } | null>(null)
  const reveal = useMutation({
    mutationFn: () => api<{ recoveryKey: string; repository: string }>(`/backups/destinations/${encodeURIComponent(dest.id)}/recovery-key`, { method: 'POST' }),
    onSuccess: setShown,
  })
  return (
    <Dialog
      open
      wide
      onClose={onClose}
      title={`Recovery key for ${dest.name}`}
      description="Backups are encrypted with this key. Keep a copy outside Cloudify (a password manager): if every server is lost, it is the only way to reach the backups from a new cluster."
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      <div className="stack">
        {shown ? (
          <>
            <Field label="Recovery key">
              <CopyField value={shown.recoveryKey} />
            </Field>
            <Field label="Repository">
              <CopyField value={shown.repository} wrap />
            </Field>
            <div className="muted" style={{ fontSize: 13 }}>
              To reconnect: add the destination again on any cluster and tick “already holds Cloudify backups”. The backups are standard{' '}
              <a href="https://restic.net" target="_blank" rel="noreferrer">
                restic
              </a>{' '}
              repositories, so they can also be read without Cloudify.
            </div>
          </>
        ) : (
          <>
            {reveal.isError && (
              <Callout tone="danger" icon={IconWarning}>
                {errorMessage(reveal.error)}
              </Callout>
            )}
            <Button icon={IconKeySquare} loading={reveal.isPending} onClick={() => reveal.mutate()}>
              Show recovery key
            </Button>
            <div className="muted" style={{ fontSize: 13 }}>
              Showing the key is recorded in the audit log.
            </div>
          </>
        )}
      </div>
    </Dialog>
  )
}

/** Restore any pod stored at a destination, including pods that no longer exist here. */
function RestoreAnyDialog({ dest, onClose }: { dest: Destination; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const authz = useAuthz()
  const nodes = useNodes(authz.can('nodes.view'))
  const q = useQuery({
    queryKey: ['backups', 'dest-snapshots', dest.id],
    queryFn: () => api<{ snapshots: BackupSnapshot[] }>(`/backups/destinations/${encodeURIComponent(dest.id)}/snapshots`),
  })
  const [snap, setSnap] = useState('')
  const [as, setAs] = useState('')
  const [node, setNode] = useState('')
  const pods = [...new Set((q.data?.snapshots ?? []).map((s) => s.pod))].sort()
  const [pod, setPod] = useState('')
  const podSnaps = (q.data?.snapshots ?? []).filter((s) => s.pod === pod)
  const restore = useMutation({
    mutationFn: () => api('/backups/restore', { method: 'POST', body: { destination: dest.id, pod, snapshot: snap, as: as.trim(), node } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: bk.overview })
      toast.success('Restore started', 'Follow it under Recent activity.')
      onClose()
    },
  })
  return (
    <Dialog
      open
      wide
      onClose={() => !restore.isPending && onClose()}
      title={`Restore from ${dest.name}`}
      description="Bring back any pod stored here, also pods that were deleted or belonged to a cluster that is gone."
      onSubmit={() => pod && restore.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={restore.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" icon={IconRestart} disabled={!pod} loading={restore.isPending}>
            Restore
          </Button>
        </>
      }
    >
      <div className="stack">
        {(q.isError || restore.isError) && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(q.error ?? restore.error)}
          </Callout>
        )}
        <Field label="Pod">
          <Select value={pod} onChange={(e) => (setPod(e.target.value), setSnap(''))} disabled={q.isPending}>
            <option value="">{q.isPending ? 'Loading…' : pods.length ? 'Choose a pod' : 'No backups stored here'}</option>
            {pods.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </Select>
        </Field>
        {pod && (
          <Field label="Backup">
            <Select value={snap} onChange={(e) => setSnap(e.target.value)}>
              <option value="">Latest</option>
              {podSnaps.map((s) => (
                <option key={s.id} value={s.id}>
                  {formatDateTime(s.time)} ({formatBytes(s.size ?? 0)})
                </option>
              ))}
            </Select>
          </Field>
        )}
        <div className="form-grid">
          <Field label="Restore as" optional hint="A new pod name. Empty: restore under the original name (replacing it if it exists).">
            <Input mono value={as} onChange={(e) => setAs(e.target.value.toLowerCase())} placeholder={pod ? `${pod}-restored` : ''} />
          </Field>
          {nodes.data && nodes.data.length > 1 && (
            <Field label="Server" optional>
              <Select value={node} onChange={(e) => setNode(e.target.value)}>
                <option value="">Automatic</option>
                {nodes.data.map((n) => (
                  <option key={n.id} value={n.id} disabled={!n.online}>
                    {n.name}
                    {!n.online ? ' (offline)' : ''}
                  </option>
                ))}
              </Select>
            </Field>
          )}
        </div>
      </div>
    </Dialog>
  )
}
