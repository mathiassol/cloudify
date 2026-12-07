import { useEffect, useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  Segmented,
  Select,
  Switch,
  Table,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import { IconInfo, IconLayer, IconMore, IconRestart, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatDateTime, pluralise, relativeTime } from '../../lib/format'
import { formatBytes, podPath, podToSpec, useNodes, wk } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import type { NodeView, Pod, Snapshot, SnapshotPolicy } from '../../lib/workloads'
import { ReplicationPanel } from './ReplicationPanel'

interface SnapshotsResponse {
  snapshots: Snapshot[]
  policy: SnapshotPolicy | null
}

const REASONS: Record<string, string> = { manual: 'Manual', scheduled: 'Scheduled', auto: 'Scheduled', 'pre-restore': 'Before restore' }

export function SnapshotsTab({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const canManage = authz.can('pods.manage', `pod:${pod.name}`)
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [taking, setTaking] = useState(false)
  const [restoring, setRestoring] = useState<Snapshot | null>(null)
  // Node names: the snapshot list shows where copies live. Fall back to ids for people without nodes.view.
  const nodes = useNodes(authz.can('nodes.view'))
  const nodeName = (id: string) => nodes.data?.find((n) => n.id === id)?.name ?? (id === pod.node ? pod.nodeName || id : id)

  const q = useQuery({
    queryKey: wk.snapshots(pod.name),
    queryFn: () => api<SnapshotsResponse>(`${podPath(pod.name)}/snapshots`),
    refetchInterval: 15_000,
  })
  const list = useMemo(() => [...(q.data?.snapshots ?? [])].sort((a, b) => b.createdAt.localeCompare(a.createdAt)), [q.data])

  const take = async () => {
    setTaking(true)
    try {
      await api(`${podPath(pod.name)}/snapshots`, { method: 'POST' })
      await qc.invalidateQueries({ queryKey: wk.snapshots(pod.name) })
      toast.success('Snapshot taken', 'Copies go to other servers in the background.')
    } catch (e) {
      toast.error(e, 'Could not take a snapshot')
    } finally {
      setTaking(false)
    }
  }

  const remove = (s: Snapshot) =>
    confirm({
      title: 'Delete this snapshot?',
      description: `The snapshot from ${formatDateTime(s.createdAt)} is deleted from every server that holds a copy.`,
      confirmLabel: 'Delete snapshot',
      onConfirm: async () => {
        await api(`/snapshots/${encodeURIComponent(s.id)}`, { method: 'DELETE' })
        await qc.invalidateQueries({ queryKey: wk.snapshots(pod.name) })
        toast.success('Snapshot deleted')
      },
    })

  const columns: Column<Snapshot>[] = [
    {
      key: 'when',
      header: 'Taken',
      primary: true,
      render: (s) => (
        <div>
          <div style={{ fontWeight: 550 }} title={formatDateTime(s.createdAt)}>
            {relativeTime(s.createdAt)}
          </div>
          <div className="muted" style={{ fontSize: 12.5 }}>
            {formatDateTime(s.createdAt)}
          </div>
        </div>
      ),
    },
    { key: 'reason', header: 'Type', render: (s) => <Badge>{REASONS[s.reason] ?? s.reason ?? 'Manual'}</Badge> },
    { key: 'size', header: 'Size', render: (s) => <span className="tnum muted">{formatBytes(s.size)}</span> },
    {
      key: 'where',
      header: 'Stored on',
      render: (s) => {
        const locs = s.locations?.length ? s.locations : [s.node]
        return (
          <span className="chips" style={{ justifyContent: 'inherit' }}>
            {locs.map((id) => (
              <span key={id} className="chip chip--static chip--ui">
                {nodeName(id)}
              </span>
            ))}
          </span>
        )
      },
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (s) =>
        canManage && (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label="Snapshot actions" />}
            items={[
              { label: 'Restore…', icon: IconRestart, onSelect: () => setRestoring(s) },
              { label: 'Delete snapshot', icon: IconTrash, danger: true, onSelect: () => remove(s) },
            ]}
          />
        ),
    },
  ]

  return (
    <div className="stack">
      {pod.nodeOnline === false && list.length > 0 && canManage && (
        <Callout tone="warning" icon={IconWarning} title="This pod’s server is offline">
          Restore the latest snapshot onto another server to bring the pod back.{' '}
          <button type="button" className="link-btn" onClick={() => setRestoring(list[0])}>
            Restore now
          </button>
        </Callout>
      )}
      <Panel
        title="Snapshots"
        description="Copies of the pod’s volumes, spec and pod secrets. Restore one to roll back, or to bring the pod back on another server if this one dies."
        actions={
          canManage && (
            <Button size="sm" variant="primary" icon={IconLayer} loading={taking} onClick={take}>
              Take snapshot
            </Button>
          )
        }
        flush
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load snapshots" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Snapshots"
            columns={columns}
            rows={q.data ? list : undefined}
            loading={q.isPending}
            rowKey={(s) => s.id}
            empty={
              <EmptyState
                compact
                icon={IconLayer}
                title="No snapshots yet"
                description={
                  (pod.volumes ?? []).length
                    ? 'Take one now, or turn on automatic snapshots below.'
                    : 'This pod has no volumes, so a snapshot only keeps its settings and secrets.'
                }
              />
            }
          />
        )}
      </Panel>
      <ReplicationPanel pod={pod} nodes={nodes.data} canManage={canManage} />
      {q.data && <PolicyPanel key={JSON.stringify(q.data.policy)} pod={pod} policy={q.data.policy} nodes={nodes.data} canManage={canManage} />}
      {restoring && <RestoreDialog pod={pod} snapshot={restoring} snapshots={list} nodes={nodes.data} nodeName={nodeName} onClose={() => setRestoring(null)} />}
      {confirmNode}
    </div>
  )
}

const INTERVALS = [
  { key: '6', label: 'Every 6 hours' },
  { key: '12', label: 'Twice a day' },
  { key: '24', label: 'Daily' },
  { key: '168', label: 'Weekly' },
] as const

function PolicyPanel({ pod, policy, nodes, canManage }: { pod: Pod; policy: SnapshotPolicy | null; nodes?: NodeView[]; canManage: boolean }) {
  const qc = useQueryClient()
  const toast = useToast()
  const initial: Required<SnapshotPolicy> = {
    enabled: policy?.enabled ?? false,
    intervalHours: policy?.intervalHours || 24,
    keep: policy?.keep || 7,
    copies: policy?.copies ?? 1,
  }
  const [p, setP] = useState(initial)
  const [busy, setBusy] = useState(false)
  const dirty = JSON.stringify(p) !== JSON.stringify(initial)
  const others = nodes ? Math.max(0, nodes.filter((n) => !n.cordoned).length - 1) : undefined
  const preset = INTERVALS.find((i) => Number(i.key) === p.intervalHours)?.key ?? 'custom'

  const save = async () => {
    setBusy(true)
    try {
      const r = await api<{ pod: Pod }>(podPath(pod.name), { method: 'PATCH', body: { ...podToSpec(pod), snapshots: p } })
      qc.setQueryData(wk.pod(pod.name), r.pod)
      await qc.invalidateQueries({ queryKey: wk.snapshots(pod.name) })
      toast.success('Snapshot schedule saved')
    } catch (e) {
      toast.error(e, 'Could not save the schedule')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Panel
      title="Automatic snapshots"
      footer={
        canManage && (
          <>
            <Button variant="ghost" disabled={!dirty || busy} onClick={() => setP(initial)}>
              Reset
            </Button>
            <Button variant="primary" disabled={!dirty} loading={busy} onClick={save}>
              Save schedule
            </Button>
          </>
        )
      }
    >
      <div className="stack" style={{ ['--gap' as string]: '20px' }}>
        <Switch
          checked={p.enabled}
          disabled={!canManage}
          onChange={(v) => setP({ ...p, enabled: v })}
          label="Take snapshots on a schedule"
          description="Older snapshots are removed automatically once there are more than you keep."
        />
        {p.enabled && (
          <>
            <div className="field">
              <span className="field__label">How often</span>
              <div className="row">
                <Segmented
                  label="Interval"
                  value={preset}
                  onChange={(k) => k !== 'custom' && setP({ ...p, intervalHours: Number(k) })}
                  options={[...INTERVALS.map((i) => ({ key: i.key as string, label: i.label })), ...(preset === 'custom' ? [{ key: 'custom', label: `Every ${p.intervalHours} h` }] : [])]}
                />
              </div>
            </div>
            <div className="form-grid">
              <Field label="Snapshots to keep" hint={`About ${keepSpan(p.intervalHours, p.keep)} of history.`}>
                <Input type="number" min={1} max={365} value={p.keep} disabled={!canManage} onChange={(e) => setP({ ...p, keep: Math.max(1, Number(e.target.value) || 1) })} className="input--narrow" />
              </Field>
              <Field
                label="Copies on other servers"
                hint={
                  others === 0
                    ? 'You have one server, so snapshots stay on it. Add a server to keep copies elsewhere.'
                    : p.copies === 0
                      ? 'Only kept on this pod’s server. If that server dies, the snapshots go with it.'
                      : `Kept on ${pluralise(p.copies, 'other server')}, so the pod survives losing this one.`
                }
              >
                <Select value={p.copies} disabled={!canManage} onChange={(e) => setP({ ...p, copies: Number(e.target.value) })} className="input--narrow">
                  {Array.from({ length: Math.max(others ?? 3, p.copies, 1) + 1 }, (_, i) => (
                    <option key={i} value={i}>
                      {i === 0 ? 'None' : i}
                    </option>
                  ))}
                </Select>
              </Field>
            </div>
          </>
        )}
        {canManage && dirty && (
          <Callout icon={IconInfo}>Saving updates the pod’s settings, which restarts it.</Callout>
        )}
      </div>
    </Panel>
  )
}

function keepSpan(intervalHours: number, keep: number): string {
  const h = intervalHours * keep
  if (h < 48) return pluralise(h, 'hour')
  if (h < 24 * 14) return pluralise(Math.round(h / 24), 'day')
  return pluralise(Math.round(h / 24 / 7), 'week')
}

function RestoreDialog({
  pod,
  snapshot,
  snapshots,
  nodes,
  nodeName,
  onClose,
}: {
  pod: Pod
  snapshot: Snapshot
  snapshots: Snapshot[]
  nodes?: NodeView[]
  nodeName: (id: string) => string
  onClose: () => void
}) {
  const qc = useQueryClient()
  const toast = useToast()
  const [snapId, setSnapId] = useState(snapshot.id)
  const [node, setNode] = useState('')
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const snap = snapshots.find((s) => s.id === snapId) ?? snapshot
  const holders = new Set(snap.locations?.length ? snap.locations : [snap.node])
  const moving = node !== '' && node !== pod.node

  useEffect(() => setTyped(''), [snapId])

  return (
    <Dialog
      open
      wide
      onClose={() => !busy && onClose()}
      dismissible={!busy}
      title={`Restore ${pod.name}`}
      description="The pod is recreated from the snapshot. Everything in its volumes is replaced with the snapshot’s copy."
      onSubmit={async () => {
        if (typed.trim() !== pod.name) return
        setBusy(true)
        try {
          const r = await api<{ pod: Pod }>(`${podPath(pod.name)}/restore`, { method: 'POST', body: { snapshot: snap.id, ...(node ? { node } : {}) } })
          qc.setQueryData(wk.pod(pod.name), r.pod)
          qc.invalidateQueries({ queryKey: wk.pods })
          qc.invalidateQueries({ queryKey: wk.snapshots(pod.name) })
          toast.success('Restoring', moving ? `${pod.name} is starting on ${nodeName(node)}.` : `${pod.name} is starting from the snapshot.`)
          onClose()
        } catch (e) {
          toast.error(e, 'Could not restore')
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="danger" icon={IconRestart} disabled={typed.trim() !== pod.name} loading={busy}>
            Restore pod
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label="Snapshot">
          <Select value={snapId} onChange={(e) => setSnapId(e.target.value)}>
            {snapshots.map((s) => (
              <option key={s.id} value={s.id}>
                {formatDateTime(s.createdAt)} ({formatBytes(s.size)})
              </option>
            ))}
          </Select>
        </Field>
        {nodes && nodes.length > 1 ? (
          <Field
            label="Restore on"
            hint="Pick another server to move the pod, for example when its server has died. Servers holding a copy restore fastest."
          >
            <Select value={node} onChange={(e) => setNode(e.target.value)}>
              <option value="">Automatic (its own server if online)</option>
              {nodes.map((n) => (
                <option key={n.id} value={n.id} disabled={!n.online}>
                  {n.name}
                  {n.id === pod.node ? ' (current)' : ''}
                  {!n.online ? ' (offline)' : holders.has(n.id) ? ' (has a copy)' : ''}
                </option>
              ))}
            </Select>
          </Field>
        ) : (
          <p className="muted" style={{ fontSize: 13 }}>
            With more servers you can also restore the pod onto a different one, which is how you bring it back after its server dies.
          </p>
        )}
        <Callout tone="warning" icon={IconWarning}>
          Changes made since {relativeTime(snap.createdAt).toLowerCase()} are lost, and the pod’s settings go back to how they were then.
          {moving && ' The pod moves to the new server.'}
        </Callout>
        <Field label={<>Type <span className="mono">{pod.name}</span> to confirm</>}>
          <Input mono autoComplete="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} />
        </Field>
      </div>
    </Dialog>
  )
}
