import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Checkbox, Field, Panel, Select, Switch, useConfirm, useToast } from '../../components'
import { IconRefresh, IconRestart, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'
import { formatBytes, podPath, wk } from '../../lib/pods'
import type { NodeView, Pod } from '../../lib/workloads'

interface Replica {
  pod: string
  enabled: boolean
  target?: string
  everyMinutes?: number
  failover?: boolean
  holder?: string
  syncedAt?: string
  size?: number
  sent?: number
  tookMs?: number
  pauseMs?: number
  error?: string
  errorAt?: string
}

const EVERY = [1, 2, 5, 10, 15, 30, 60]
const ZERO = '0001-01-01T00:00:00Z'

/** Pod → Snapshots: continuous copies on another server, and failover. */
export function ReplicationPanel({ pod, nodes, canManage }: { pod: Pod; nodes?: NodeView[]; canManage: boolean }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const key = ['replication', pod.name]
  const q = useQuery({
    queryKey: key,
    queryFn: () => api<{ replication: Replica }>(`${podPath(pod.name)}/replication`).then((r) => r.replication),
    refetchInterval: 15_000,
  })
  const r = q.data
  const [draft, setDraft] = useState<Replica | null>(null)
  useEffect(() => setDraft(null), [r?.enabled, r?.target, r?.everyMinutes, r?.failover])
  const d = draft ?? r
  const stateless = (pod.volumes ?? []).every((v) => !!v.from) && pod.isolation !== 'vm'
  const others = (nodes ?? []).filter((n) => n.id !== pod.node)
  const name = (id?: string) => nodes?.find((n) => n.id === id)?.name ?? id ?? ''

  const save = useMutation({
    mutationFn: (v: Replica) =>
      api<{ replication: Replica }>(`${podPath(pod.name)}/replication`, {
        method: 'PUT',
        body: { enabled: v.enabled, target: v.target ?? '', everyMinutes: v.everyMinutes ?? 0, failover: !!v.failover },
      }),
    onSuccess: (res) => {
      qc.setQueryData(key, res.replication)
      setDraft(null)
      toast.success('Saved')
    },
    onError: (e) => toast.error(e, 'Could not save'),
  })
  const sync = useMutation({
    mutationFn: () => api<{ replication: Replica }>(`${podPath(pod.name)}/replication/sync`, { method: 'POST' }),
    onSuccess: (res) => {
      qc.setQueryData(key, res.replication)
      toast.success('Copied', `${formatBytes(res.replication.sent)} sent, paused ${res.replication.pauseMs ?? 0} ms.`)
    },
    onError: (e) => toast.error(e, 'Could not copy'),
  })
  const promote = useMutation({
    mutationFn: () => api(`${podPath(pod.name)}/replication/promote`, { method: 'POST', body: { force: false } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: wk.pod(pod.name) })
      qc.invalidateQueries({ queryKey: key })
      toast.success('Starting from the copy', `${pod.name} is starting on ${name(r?.holder)}.`)
    },
    onError: (e) => toast.error(e, 'Could not start from the copy'),
  })

  if (!d || pod.isolation === 'vm') return null
  const synced = r?.syncedAt && r.syncedAt !== ZERO ? r.syncedAt : null
  const failing = r?.error && r.errorAt && (!synced || r.errorAt > synced)
  const dirty = draft !== null
  const serverDown = pod.nodeOnline === false

  return (
    <Panel
      title="Copy on another server"
      description={
        stateless
          ? 'This pod has no volumes. With failover on, it starts on another server when its own is gone.'
          : 'Its volumes are copied to another server every few minutes; only changes travel. If its server dies, it starts there from the copy.'
      }
      actions={
        canManage &&
        r?.enabled &&
        !stateless && (
          <Button size="sm" icon={IconRefresh} loading={sync.isPending} onClick={() => sync.mutate()} disabled={serverDown}>
            Copy now
          </Button>
        )
      }
    >
      <div className="stack">
        {!stateless && (
          <Switch
            checked={d.enabled}
            disabled={!canManage || others.length === 0}
            onChange={(v) => setDraft({ ...d, enabled: v, failover: v ? d.failover : false })}
            label="Keep a copy on another server"
            description={
              others.length === 0
                ? 'Add a second server to keep a copy.'
                : 'At the end of each copy the pod is paused for a moment, so the copy is consistent (like a power cut, which databases recover from).'
            }
          />
        )}
        {(d.enabled || stateless) && (
          <>
            {d.enabled && (
              <div className="row" style={{ ['--gap' as string]: '12px', alignItems: 'flex-end' }}>
                <Field label="Copy on">
                  <Select value={d.target ?? ''} disabled={!canManage} onChange={(e) => setDraft({ ...d, target: e.target.value })}>
                    <option value="">Automatic (most free disk)</option>
                    {others.map((n) => (
                      <option key={n.id} value={n.id}>
                        {n.name}
                      </option>
                    ))}
                  </Select>
                </Field>
                <Field label="How often">
                  <Select
                    value={String(d.everyMinutes || 5)}
                    disabled={!canManage}
                    onChange={(e) => setDraft({ ...d, everyMinutes: Number(e.target.value) })}
                    className="input--narrow"
                  >
                    {EVERY.map((m) => (
                      <option key={m} value={m}>
                        {m === 1 ? 'Every minute' : m === 60 ? 'Every hour' : `Every ${m} minutes`}
                      </option>
                    ))}
                  </Select>
                </Field>
              </div>
            )}
            <Checkbox
              checked={!!d.failover}
              disabled={!canManage}
              onChange={(v) => setDraft({ ...d, failover: v })}
              label="Fail over automatically"
              description={
                stateless
                  ? 'When its server stops answering for half a minute, the pod starts on another server.'
                  : 'When its server stops answering for half a minute, the pod starts from its last copy; changes after that copy are lost. Needs three servers, or Cloudflare set up, to tell a dead server from a broken link.'
              }
            />
          </>
        )}
        {dirty && canManage && (
          <div className="row" style={{ ['--gap' as string]: '8px' }}>
            <Button size="sm" variant="primary" loading={save.isPending} onClick={() => save.mutate(draft!)}>
              Save
            </Button>
            <Button size="sm" variant="ghost" onClick={() => setDraft(null)}>
              Cancel
            </Button>
          </div>
        )}
        {r?.enabled && !dirty && (
          <div className="row muted" style={{ ['--gap' as string]: '12px', fontSize: 13 }}>
            {synced ? (
              <span>
                Last copy {relativeTime(synced).toLowerCase()} on {name(r.holder)}: {formatBytes(r.size)}, paused {r.pauseMs ?? 0} ms
              </span>
            ) : (
              <span>The first copy starts within half a minute.</span>
            )}
            {r.failover && <Badge tone="accent">Failover on</Badge>}
          </div>
        )}
        {failing && (
          <Callout tone="warning" icon={IconWarning} title="The last copy failed">
            {r!.error}
          </Callout>
        )}
        {q.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(q.error)}
          </Callout>
        )}
        {canManage && serverDown && synced && r?.holder && (
          <Callout tone="danger" icon={IconWarning} title={`${pod.nodeName || 'Its server'} is offline`}>
            <div className="stack" style={{ ['--gap' as string]: '8px' }}>
              <span>
                Start {pod.name} on {name(r.holder)} from the copy taken {relativeTime(synced).toLowerCase()}. Changes after it are lost.
              </span>
              <div>
                <Button
                  size="sm"
                  variant="danger"
                  icon={IconRestart}
                  loading={promote.isPending}
                  onClick={() =>
                    confirm({
                      title: `Start ${pod.name} from its copy?`,
                      description: `It starts on ${name(r.holder)} with the data of ${relativeTime(synced).toLowerCase()}. If ${pod.nodeName} comes back, its copy of the pod is removed.`,
                      confirmLabel: 'Start from copy',
                      variant: 'danger',
                      onConfirm: () => promote.mutateAsync(),
                    })
                  }
                >
                  Start from the copy
                </Button>
              </div>
            </div>
          </Callout>
        )}
      </div>
      {confirmNode}
    </Panel>
  )
}
