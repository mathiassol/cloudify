import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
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
  Meter,
  PageHeader,
  Panel,
  Skeleton,
  StatusDot,
  Tabs,
  useToast,
} from '../components'
import { IconActivity, IconAdd, IconEdit, IconLock, IconMore, IconNodes, IconRoute, IconUnlock, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { relativeTime } from '../lib/format'
import { formatMB, isMissingRoute, podPath, usePods, useNodes, wk } from '../lib/pods'
import { useAuthz } from '../lib/session'
import type { JoinToken, NodeView, Pod } from '../lib/workloads'
import { PhaseBadge } from '../features/pods/bits'
import { MetricsPanel } from '../features/metrics/MetricsPanel'
import { PendingJoins, SetupScriptForm, SetupScripts } from '../features/nodes/Provisioning'
import { DrainDialog, DrainStatus } from '../features/nodes/Drain'

export function Nodes() {
  const authz = useAuthz()
  const nodes = useNodes()
  const pods = usePods({ enabled: authz.canAny('pods.view') })
  const [adding, setAdding] = useState(false)
  const canManage = authz.can('nodes.manage')
  const list = nodes.data ?? []
  const online = list.filter((n) => n.online).length

  return (
    <>
      <PageHeader
        title="Nodes"
        description={
          nodes.data
            ? `${online} of ${list.length} ${list.length === 1 ? 'server' : 'servers'} online. Every server is an equal peer: any of them can serve the console and run pods.`
            : 'The servers in your cluster.'
        }
        actions={
          canManage && (
            <Button variant="primary" icon={IconAdd} onClick={() => setAdding(true)}>
              Add server
            </Button>
          )
        }
      />
      {canManage && <PendingJoins />}
      {nodes.isError && (
        <Callout tone="danger" icon={IconWarning} className="mb-16">
          {errorMessage(nodes.error)}
        </Callout>
      )}
      <div className="node-grid">
        {nodes.isPending
          ? [0, 1].map((i) => (
              <Panel key={i} padded>
                <div className="stack">
                  <Skeleton width={160} height={18} />
                  <Skeleton height={8} />
                  <Skeleton height={8} />
                </div>
              </Panel>
            ))
          : list.map((n) => <NodeCard key={n.id} node={n} pods={(pods.data ?? []).filter((p) => p.node === n.id)} canManage={canManage} />)}
      </div>
      {nodes.data && list.length === 0 && (
        <Panel>
          <EmptyState icon={IconNodes} title="No servers yet" />
        </Panel>
      )}
      {canManage && <SetupScripts />}
      {adding && <AddServerDialog onClose={() => setAdding(false)} />}
    </>
  )
}

function NodeCard({ node: n, pods, canManage }: { node: NodeView; pods: Pod[]; canManage: boolean }) {
  const [history, setHistory] = useState(false)
  const hw = n.hardware
  const qc = useQueryClient()
  const toast = useToast()
  const [renaming, setRenaming] = useState(false)
  const [draining, setDraining] = useState(false)
  const [labelling, setLabelling] = useState(false)
  const patch = useMutation({
    mutationFn: (body: Record<string, unknown>) => api<{ node: NodeView }>(`/nodes/${encodeURIComponent(n.id)}`, { method: 'PATCH', body }),
    onSuccess: () => qc.invalidateQueries({ queryKey: wk.nodes }),
    onError: (e) => toast.error(e, 'Could not update the server'),
  })
  const memUsed = hw.memoryMB ? (hw.memoryMB - hw.memFreeMB) / hw.memoryMB : 0
  const osLine = [hw.os && hw.os[0].toUpperCase() + hw.os.slice(1), hw.arch, hw.kernel && `kernel ${hw.kernel}`].filter(Boolean).join(', ')

  return (
    <Panel className="node-card">
      <div className="node-card__head">
        <div className="grow">
          <div className="node-card__name">
            <span className="truncate">{n.name}</span>
            {n.self && <Badge>This server</Badge>}
            {n.cordoned && (
              <Badge tone="warning">
                <IconLock size={12} /> Cordoned
              </Badge>
            )}
          </div>
          <div className="node-card__meta">
            {osLine || hw.hostname}
            {meshLabel(n) && <span className="muted"> · {meshLabel(n)}</span>}
          </div>
          {Object.keys(n.labels ?? {}).length > 0 && (
            <div className="row" style={{ ['--gap' as string]: '4px', marginTop: 4 }}>
              {Object.entries(n.labels ?? {}).map(([k, v]) => (
                <Badge key={k}>
                  <span className="mono">
                    {k}={v}
                  </span>
                </Badge>
              ))}
            </div>
          )}
        </div>
        <Button size="sm" variant="ghost" icon={IconActivity} onClick={() => setHistory(true)}>
          History
        </Button>
        <StatusDot tone={n.online ? 'success' : 'danger'} label={n.online ? 'Online' : `Offline, seen ${relativeTime(n.lastSeen).toLowerCase()}`} />
        {canManage && (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${n.name}`} />}
            items={[
              { label: 'Rename', icon: IconEdit, onSelect: () => setRenaming(true) },
              { label: 'Labels…', icon: IconEdit, onSelect: () => setLabelling(true) },
              n.cordoned
                ? { label: 'Allow new pods', icon: IconUnlock, onSelect: () => patch.mutate({ cordoned: false }) }
                : { label: 'Stop scheduling new pods', icon: IconLock, onSelect: () => patch.mutate({ cordoned: true }) },
              { label: 'Move all pods away…', icon: IconRoute, onSelect: () => setDraining(true), hidden: !n.online || pods.length === 0 },
            ]}
          />
        )}
      </div>

      <DrainStatus node={n} />
      <div className="node-card__body">
        <div className="node-spec">
          <span className="node-spec__label">CPU</span>
          <span className="node-spec__value">
            {hw.cpu.model || 'Unknown CPU'}
            <span className="muted">
              {hw.cpu.cores ? `, ${hw.cpu.cores} cores` : ''}
              {hw.cpu.threads ? `, ${hw.cpu.threads} threads` : ''}
            </span>
          </span>
        </div>
        {hw.memoryMB > 0 ? (
          <Meter label="Memory" detail={`${formatMB(hw.memoryMB - hw.memFreeMB)} of ${formatMB(hw.memoryMB)}`} value={memUsed} />
        ) : (
          <div className="node-spec">
            <span className="node-spec__label">Memory</span>
            <span className="node-spec__value muted">Not reported</span>
          </div>
        )}
        {(hw.disks ?? []).filter((d) => d.totalGB >= 1).slice(0, 4).map((d) => (
          <Meter
            key={d.mount}
            label={<span className="mono">{d.mount}</span>}
            detail={`${(d.totalGB - d.freeGB).toFixed(0)} of ${d.totalGB.toFixed(0)} GB`}
            value={d.totalGB ? (d.totalGB - d.freeGB) / d.totalGB : 0}
          />
        ))}
        {(hw.gpus ?? []).length > 0 && (
          <div className="node-spec">
            <span className="node-spec__label">GPU</span>
            <span className="node-spec__value">{hw.gpus!.map((g) => g.name || g.vendor).join(', ')}</span>
          </div>
        )}
        <div className="node-spec">
          <span className="node-spec__label">Runs</span>
          <span className="row" style={{ ['--gap' as string]: '6px' }}>
            <RuntimeBadge on={hw.runtimes.container} label="Containers" />
            <RuntimeBadge on={hw.runtimes.sandbox} label="Sandbox (gVisor)" />
            <RuntimeBadge on={hw.runtimes.vm} label="VMs (KVM)" />
          </span>
        </div>
        {(n.lanIp || n.publicIp || hw.publicIp) && (
          <div className="node-spec">
            <span className="node-spec__label">Addresses</span>
            <span className="node-spec__value mono">
              {[n.lanIp && `${n.lanIp} (LAN)`, (n.publicIp || hw.publicIp) && `${n.publicIp || hw.publicIp} (public)`].filter(Boolean).join(', ')}
            </span>
          </div>
        )}
      </div>

      {pods.length > 0 && (
        <ul className="node-card__pods">
          {pods.map((p) => (
            <li key={p.name}>
              <Link to={podPath(p.name)} className="list-link mono truncate">
                {p.name}
              </Link>
              <PhaseBadge pod={p} />
            </li>
          ))}
        </ul>
      )}
      <div className="node-card__foot muted">
        Version {n.version || 'unknown'}, joined {relativeTime(n.joinedAt).toLowerCase()}
      </div>
      {draining && <DrainDialog node={n} onClose={() => setDraining(false)} />}
      {labelling && <LabelsDialog node={n} onClose={() => setLabelling(false)} onSave={(labels) => patch.mutateAsync({ labels })} />}
      {renaming && <RenameDialog node={n} onClose={() => setRenaming(false)} onSave={(name) => patch.mutateAsync({ name })} />}
      {history && (
        <Dialog open wide onClose={() => setHistory(false)} title={`${n.name}: usage history`}>
          <MetricsPanel kind="node" id={n.id} title="CPU, memory, disk and network" />
        </Dialog>
      )}
    </Panel>
  )
}

function RuntimeBadge({ on, label }: { on: boolean; label: string }) {
  return (
    <Badge tone={on ? 'success' : 'neutral'} className={on ? undefined : 'badge--off'}>
      {label}
    </Badge>
  )
}

function RenameDialog({ node, onClose, onSave }: { node: NodeView; onClose: () => void; onSave: (name: string) => Promise<unknown> }) {
  const [name, setName] = useState(node.name)
  const [busy, setBusy] = useState(false)
  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      title={`Rename ${node.name}`}
      onSubmit={async () => {
        if (!name.trim()) return
        setBusy(true)
        try {
          await onSave(name.trim())
          onClose()
        } catch {
          /* toast shown by mutation */
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy} disabled={!name.trim()}>
            Save name
          </Button>
        </>
      }
    >
      <Field label="Name" hint="Shown in the console and when choosing where pods run.">
        <Input autoFocus value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
    </Dialog>
  )
}

function AddServerDialog({ onClose }: { onClose: () => void }) {
  const [tab, setTab] = useState<'command' | 'script'>('command')
  return (
    <Dialog
      open
      onClose={onClose}
      wide
      title="Add a server"
      description="Any fresh Ubuntu 22.04+ or Debian 12+ machine. It installs Cloudify and joins this cluster as an equal peer: it can serve the console and run pods."
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      <Tabs<'command' | 'script'>
        label="How to add the server"
        value={tab}
        onChange={setTab}
        items={[
          { key: 'command', label: 'Run a command' },
          { key: 'script', label: 'Provider setup script' },
        ]}
      />
      <div className="tab-panel" style={{ paddingTop: 16 }}>
        {tab === 'command' ? <JoinCommand /> : <SetupScriptForm />}
      </div>
    </Dialog>
  )
}

function JoinCommand() {
  const [token, setToken] = useState<JoinToken | null>(null)
  const [missing, setMissing] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [now, setNow] = useState(Date.now())

  const create = async () => {
    setBusy(true)
    setError(null)
    try {
      setToken(await api<JoinToken>('/cluster/join-tokens', { method: 'POST', body: { expiresInMinutes: 60 } }))
    } catch (e) {
      if (isMissingRoute(e)) setMissing(true)
      else setError(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  useEffect(() => {
    void create()
  }, [])

  useEffect(() => {
    if (!token) return
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [token])

  const left = token ? Math.max(0, new Date(token.expiresAt).getTime() - now) : 0
  const mins = Math.floor(left / 60000)
  const secs = Math.floor((left % 60000) / 1000)

  return (
    <>
      {missing ? (
        <Callout icon={IconWarning} tone="warning" title="Adding servers isn’t available on this version yet">
          Update Cloudify on this server to get join commands.
        </Callout>
      ) : error ? (
        <Callout icon={IconWarning} tone="danger" title="Could not create a join command">
          {error}{' '}
          <button type="button" className="link-btn" onClick={create}>
            Try again
          </button>
        </Callout>
      ) : !token ? (
        <Skeleton height={44} />
      ) : (
        <div className="stack">
          <CopyField value={token.command} wrap large label="Copy command" />
          <div className="row row--between">
            <span className="muted" style={{ fontSize: 13 }}>
              {left > 0 ? (
                <>
                  Expires in{' '}
                  <span className="tnum">
                    {mins}:{String(secs).padStart(2, '0')}
                  </span>
                </>
              ) : (
                'This command has expired.'
              )}
            </span>
            <Button size="sm" variant="ghost" loading={busy} onClick={create}>
              New command
            </Button>
          </div>
          <Callout>
            Run it on the new server as root. It shows up on this page within a minute of finishing. The command works once and expires in an hour;
            keep it private.
          </Callout>
        </div>
      )}
    </>
  )
}

const meshPaths: Record<string, string> = {
  'direct-lan': 'Direct over LAN',
  'direct-internet': 'Direct over the internet',
  relay: 'Relayed through Cloudflare',
  connecting: 'Mesh connecting',
}

/** Short description of the mesh link to another server ('' for self or no mesh). */
function meshLabel(n: NodeView): string {
  const p = n.peer?.path
  if (n.self || !p) return ''
  const label = meshPaths[p] ?? p
  return n.peer?.rttMs ? `${label}, ${Math.round(n.peer.rttMs)} ms` : label
}

function LabelsDialog({ node, onClose, onSave }: { node: NodeView; onClose: () => void; onSave: (labels: Record<string, string>) => Promise<unknown> }) {
  const [text, setText] = useState(
    Object.entries(node.labels ?? {})
      .map(([k, v]) => `${k}=${v}`)
      .join(', '),
  )
  const [busy, setBusy] = useState(false)
  const parts = text.split(/[,\s]+/).filter(Boolean)
  const bad = parts.some((p) => !/^[^=\s]+=/.test(p))
  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      title={`Labels of ${node.name}`}
      description="Pods can require labels to run only on matching servers (Placement in a pod's settings)."
      onSubmit={async () => {
        if (bad) return
        const labels: Record<string, string> = {}
        for (const p of parts) {
          const i = p.indexOf('=')
          labels[p.slice(0, i)] = p.slice(i + 1)
        }
        setBusy(true)
        try {
          await onSave(labels)
          onClose()
        } catch {
          /* toast shown by mutation */
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy} disabled={bad}>
            Save labels
          </Button>
        </>
      }
    >
      <Field label="Labels" hint="key=value, separated by commas, e.g. disk=ssd, region=eu." error={bad ? 'Write each label as key=value.' : undefined}>
        <Input autoFocus mono value={text} onChange={(e) => setText(e.target.value)} placeholder="disk=ssd" />
      </Field>
    </Dialog>
  )
}
