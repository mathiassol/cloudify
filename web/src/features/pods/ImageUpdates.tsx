import { useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Dialog, Field, Input, Panel, Select, useConfirm, useToast } from '../../components'
import { IconInfo, IconRestart, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'
import { useAuthz } from '../../lib/session'
import type { Pod } from '../../lib/workloads'

type Mode = 'off' | 'notify' | 'auto'

export interface ImageState {
  pod: string
  image: string
  current?: string
  latest?: string
  available: boolean
  checkedAt?: string
  error?: string
  updating?: boolean
  step?: string
  previous?: string
  checkable: boolean
  lastUpdate?: { at: string; trigger: string; from: string; to: string; ok: boolean; rolledBack?: boolean; message?: string }
  policy: { mode: Mode; window?: string }
}

const STEPS: Record<string, string> = {
  snapshot: 'Taking a snapshot',
  pull: 'Pulling the new image',
  restart: 'Restarting',
  verify: 'Waiting for the pod to run and pass its health check',
  rollback: 'Rolling back',
}

export const short = (d?: string) => (d ?? '').replace(/^sha256:/, '').slice(0, 12)

export const imageKey = (pod: string) => ['images', pod] as const

export function useImage(pod: string) {
  return useQuery({
    queryKey: imageKey(pod),
    queryFn: () => api<{ image: ImageState }>(`/images/${encodeURIComponent(pod)}`).then((r) => r.image),
    refetchInterval: (q) => (q.state.data?.updating ? 2000 : 30_000),
  })
}

function useUpdate(pod: Pod) {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const start = () =>
    confirm({
      title: `Update ${pod.name}?`,
      description: `The pod restarts on the newest ${pod.image}. ${
        pod.volumes?.length ? 'A snapshot is taken first. ' : ''
      }If it does not come back${pod.healthCheck ? ' healthy' : ''} within 5 minutes, the previous image${pod.volumes?.length ? ' and data are' : ' is'} restored.`,
      confirmLabel: 'Update now',
      onConfirm: async () => {
        await api(`/images/${encodeURIComponent(pod.name)}/update`, { method: 'POST' })
        toast.success(`Updating ${pod.name}`)
        qc.invalidateQueries({ queryKey: imageKey(pod.name) })
      },
    })
  return { start, confirmNode }
}

/** Banner on the pod page while a newer image is waiting, updating, or after a failed update. */
export function ImageUpdateCallout({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const canManage = authz.can('pods.manage', `pod:${pod.name}`)
  const q = useImage(pod.name)
  const { start, confirmNode } = useUpdate(pod)
  const s = q.data
  if (!s) return null
  const lu = s.lastUpdate
  const recentFailure = lu && !lu.ok && Date.now() - new Date(lu.at).getTime() < 24 * 3600_000
  if (s.updating)
    return (
      <Callout tone="accent" icon={IconRestart} title={`Updating ${pod.image}`}>
        {STEPS[s.step ?? ''] ?? 'Working'}…
      </Callout>
    )
  if (recentFailure)
    return (
      <Callout tone="warning" icon={IconWarning} title={`The update ${relativeTime(lu.at)} did not work`}>
        {lu.message}
      </Callout>
    )
  if (!s.available) return null
  return (
    <>
      <Callout tone="accent" icon={IconInfo} title={`A newer ${pod.image} is available`}>
        <div className="row" style={{ ['--gap' as string]: '10px', marginTop: 4, flexWrap: 'wrap' }}>
          <span className="muted mono" style={{ fontSize: 12.5 }}>
            {short(s.current)} → {short(s.latest)}
          </span>
          {s.policy.mode === 'auto' && <span className="muted">Updates automatically{s.policy.window ? ` (${s.policy.window})` : ''}.</span>}
          {canManage && (
            <Button size="sm" variant="primary" onClick={start}>
              Update now
            </Button>
          )}
        </div>
      </Callout>
      {confirmNode}
    </>
  )
}

/** Overview → Image updates: state, check now, policy, rollback. */
export function ImageUpdatesPanel({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const canManage = authz.can('pods.manage', `pod:${pod.name}`)
  const qc = useQueryClient()
  const toast = useToast()
  const q = useImage(pod.name)
  const { start, confirmNode } = useUpdate(pod)
  const [confirm, rollbackNode] = useConfirm()
  const [editing, setEditing] = useState(false)
  const s = q.data
  const check = useMutation({
    mutationFn: () => api<{ image: ImageState }>(`/images/${encodeURIComponent(pod.name)}/check`, { method: 'POST' }),
    onSuccess: (r) => qc.setQueryData(imageKey(pod.name), r.image),
    onError: (e) => toast.error(e, 'Could not check the registry'),
  })
  if (!s || !s.checkable) return null
  const rollback = () =>
    confirm({
      title: `Switch ${pod.name} back to the previous image?`,
      description: `It restarts on ${short(s.previous)}. Data is not changed; to undo data changes too, restore the snapshot taken before the update.`,
      confirmLabel: 'Switch back',
      onConfirm: async () => {
        await api(`/images/${encodeURIComponent(pod.name)}/rollback`, { method: 'POST' })
        qc.invalidateQueries({ queryKey: imageKey(pod.name) })
      },
    })
  const state =
    s.policy.mode === 'off' ? (
      <span className="muted">Not checked</span>
    ) : s.updating ? (
      <Badge tone="accent">Updating</Badge>
    ) : s.error ? (
      <span className="row" style={{ ['--gap' as string]: '6px', display: 'inline-flex' }} title={s.error}>
        <Badge tone="warning">Check failed</Badge>
        <span className="muted truncate">{s.error}</span>
      </span>
    ) : !s.checkedAt ? (
      <span className="muted">Not checked yet</span>
    ) : s.available ? (
      <Badge tone="accent">Newer image available</Badge>
    ) : (
      <Badge tone="success">Up to date</Badge>
    )
  return (
    <Panel
      title="Image updates"
      actions={
        s.policy.mode !== 'off' && (
          <Button size="sm" variant="ghost" loading={check.isPending} onClick={() => check.mutate()}>
            Check now
          </Button>
        )
      }
    >
      <dl className="kv kv--stacked">
        <dt>State</dt>
        <dd>{state}</dd>
        {s.current && (
          <>
            <dt>Running</dt>
            <dd className="mono">
              {short(s.current)}
              {s.available && <span className="muted"> → {short(s.latest)} in the registry</span>}
            </dd>
          </>
        )}
        {s.checkedAt && (
          <>
            <dt>Checked</dt>
            <dd>{relativeTime(s.checkedAt)}</dd>
          </>
        )}
        <dt>When a new image appears</dt>
        <dd>
          {s.policy.mode === 'auto'
            ? `Update automatically${s.policy.window ? ` (${s.policy.window})` : ''}`
            : s.policy.mode === 'notify'
              ? 'Notify me'
              : 'Do not check'}{' '}
          {canManage && (
            <button type="button" className="link-btn" onClick={() => setEditing(true)}>
              Change
            </button>
          )}
        </dd>
        {s.lastUpdate && (
          <>
            <dt>Last update</dt>
            <dd>
              {s.lastUpdate.ok ? <Badge tone="success">OK</Badge> : <Badge tone="danger">{s.lastUpdate.rolledBack ? 'Rolled back' : 'Failed'}</Badge>}{' '}
              <span className="muted">
                {relativeTime(s.lastUpdate.at)}
                {s.lastUpdate.message ? `: ${s.lastUpdate.message}` : ''}
              </span>
            </dd>
          </>
        )}
      </dl>
      {canManage && (s.available || s.previous) && !s.updating && (
        <div className="row" style={{ ['--gap' as string]: '8px', marginTop: 12 }}>
          {s.available && (
            <Button size="sm" variant="primary" onClick={start}>
              Update now
            </Button>
          )}
          {s.previous && (
            <Button size="sm" icon={IconRestart} onClick={rollback}>
              Back to previous image
            </Button>
          )}
        </div>
      )}
      {editing && <PolicyDialog pod={pod.name} state={s} onClose={() => setEditing(false)} />}
      {confirmNode}
      {rollbackNode}
    </Panel>
  )
}

function PolicyDialog({ pod, state, onClose }: { pod: string; state: ImageState; onClose: () => void }) {
  const qc = useQueryClient()
  const [mode, setMode] = useState<Mode>(state.policy.mode)
  const [window, setWindow] = useState(state.policy.window ?? '')
  const save = useMutation({
    mutationFn: () =>
      api<{ image: ImageState }>(`/images/${encodeURIComponent(pod)}/policy`, { method: 'PUT', body: { mode, window: mode === 'auto' ? window : '' } }),
    onSuccess: (r) => {
      qc.setQueryData(imageKey(pod), r.image)
      onClose()
    },
  })
  return (
    <PolicyDialogShell onClose={onClose} pending={save.isPending} onSave={() => save.mutate()}>
      {save.isError && (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(save.error)}
        </Callout>
      )}
      <Field label="When a newer image appears">
        <Select value={mode} onChange={(e) => setMode(e.target.value as Mode)}>
          <option value="notify">Notify me</option>
          <option value="auto">Update automatically</option>
          <option value="off">Do not check</option>
        </Select>
      </Field>
      {mode === 'auto' && (
        <>
          <p className="muted" style={{ margin: 0, fontSize: 13 }}>
            Cloudify takes a snapshot, pulls the image and restarts the pod. If it does not come back (and pass its health check, if it has one) within 5
            minutes, the previous image and data are restored and you are notified.
          </p>
          <Field
            label="Only start updates at"
            optional
            hint='Cron, e.g. "0 4 * * *" for 04:00 server time, or "CRON_TZ=Europe/Oslo 0 4 * * 0" for Sundays. Empty: any time.'
          >
            <Input mono value={window} onChange={(e) => setWindow(e.target.value)} placeholder="0 4 * * *" />
          </Field>
        </>
      )}
    </PolicyDialogShell>
  )
}

function PolicyDialogShell({ children, onClose, onSave, pending }: { children: ReactNode; onClose: () => void; onSave: () => void; pending: boolean }) {
  return (
    <Dialog
      open
      onClose={() => !pending && onClose()}
      title="Image updates"
      onSubmit={onSave}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={pending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={pending}>
            Save
          </Button>
        </>
      }
    >
      <div className="stack">{children}</div>
    </Dialog>
  )
}
