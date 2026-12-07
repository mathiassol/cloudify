import { useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Callout, Dialog, Field, Select, SkeletonText, useToast } from '../../components'
import { IconInfo, IconRoute, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatBytes, podPath, wk } from '../../lib/pods'
import type { NodeView, Pod } from '../../lib/workloads'

export interface Move {
  id: string
  pods: string[]
  from: string
  to: string
  state: 'running' | 'done' | 'failed'
  step?: string
  error?: string
  bytes?: number
  reason?: string
  startedAt: string
  finishedAt?: string
}

interface MovePlan {
  pods: string[]
  fromName: string
  toName: string
  bytes: number
  memoryMB: number
  warnings?: string[]
}

/** The running move of a pod, if any (polled while one runs). */
export function usePodMove(pod: string) {
  return useQuery({
    queryKey: ['moves', pod],
    queryFn: () => api<{ moves: Move[] }>(`/moves?pod=${encodeURIComponent(pod)}`).then((r) => r.moves?.[0] ?? null),
    refetchInterval: (q) => (q.state.data?.state === 'running' ? 2_000 : 30_000),
  })
}

/** Pod → Move to another server. */
export function MoveDialog({ pod, nodes, onClose }: { pod: Pod; nodes: NodeView[]; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const targets = nodes.filter((n) => n.id !== pod.node)
  const [node, setNode] = useState(() => targets.find((n) => n.online && !n.cordoned)?.id ?? '')
  const [moveId, setMoveId] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const plan = useQuery({
    queryKey: ['move-plan', pod.name, node],
    queryFn: () => api<{ plan: MovePlan }>(`${podPath(pod.name)}/move`, { method: 'POST', body: { node, dryRun: true } }).then((r) => r.plan),
    enabled: !!node && !moveId,
    retry: false,
  })
  const move = useQuery({
    queryKey: ['moves', 'one', moveId],
    queryFn: () => api<{ move: Move }>(`/moves/${moveId}`).then((r) => r.move),
    enabled: !!moveId,
    refetchInterval: (q) => (q.state.data && q.state.data.state !== 'running' ? false : 1_500),
  })
  const state = move.data?.state

  useEffect(() => {
    if (!state || state === 'running') return
    qc.invalidateQueries({ queryKey: wk.pods })
    qc.invalidateQueries({ queryKey: wk.pod(pod.name) })
    qc.invalidateQueries({ queryKey: ['moves', pod.name] })
    if (state === 'done') {
      toast.success('Moved', `${(move.data?.pods ?? [pod.name]).join(', ')} now run${move.data?.pods.length === 1 ? 's' : ''} on ${plan.data?.toName ?? 'the new server'}.`)
      onClose()
    }
  }, [state]) // eslint-disable-line react-hooks/exhaustive-deps

  const running = !!moveId && (!state || state === 'running')
  const p = plan.data
  return (
    <Dialog
      open
      wide
      onClose={() => !busy && onClose()}
      dismissible={!busy}
      title={`Move ${pod.name}`}
      description="The pod stops, its volumes, logs and metrics history are copied to the other server, and it starts there. It is down for about as long as the copy takes."
      onSubmit={async () => {
        if (running) return
        setBusy(true)
        try {
          const r = await api<{ move: Move }>(`${podPath(pod.name)}/move`, { method: 'POST', body: { node } })
          setMoveId(r.move.id)
          qc.invalidateQueries({ queryKey: ['moves', pod.name] })
        } catch (e) {
          toast.error(e, 'Could not move')
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            {running ? 'Close (keeps moving)' : 'Cancel'}
          </Button>
          {!moveId || state === 'failed' ? (
            <Button type="submit" variant="primary" icon={IconRoute} disabled={!p || plan.isFetching} loading={busy}>
              {state === 'failed' ? 'Try again' : 'Move pod'}
            </Button>
          ) : (
            <Button variant="primary" loading disabled>
              Moving
            </Button>
          )}
        </>
      }
    >
      <div className="stack">
        <Field label="Move to">
          <Select value={node} onChange={(e) => setNode(e.target.value)} disabled={!!moveId && state !== 'failed'}>
            {targets.map((n) => (
              <option key={n.id} value={n.id} disabled={!n.online || n.cordoned}>
                {n.name}
                {!n.online ? ' (offline)' : n.cordoned ? ' (cordoned)' : ''}
              </option>
            ))}
          </Select>
        </Field>
        {plan.isFetching && !p && <SkeletonText lines={2} />}
        {plan.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(plan.error)}
          </Callout>
        )}
        {p && !moveId && (
          <Callout tone="accent" icon={IconInfo}>
            <div className="stack" style={{ ['--gap' as string]: '4px' }}>
              <span>
                {formatBytes(p.bytes)} of data to copy from {p.fromName} to {p.toName}
                {p.memoryMB > 0 && `, ${p.memoryMB} MB of memory limits`}.
              </span>
              {p.pods.length > 1 && (
                <span>
                  These pods share volumes and move together: <span className="mono">{p.pods.join(', ')}</span>
                </span>
              )}
              {p.warnings
                ?.filter((w) => !w.includes('move together'))
                .map((w) => (
                  <span key={w} className="muted">
                    {w}
                  </span>
                ))}
            </div>
          </Callout>
        )}
        {moveId && running && (
          <Callout tone="accent" icon={IconRoute} title="Moving">
            {move.data?.step ? capitalise(move.data.step) : 'Starting'}
            {move.data?.bytes ? ` (${formatBytes(move.data.bytes)})` : ''}…
          </Callout>
        )}
        {state === 'failed' && (
          <Callout tone="danger" icon={IconWarning} title="The move failed">
            {move.data?.error}. The pod stays on its old server, as it was.
          </Callout>
        )}
      </div>
    </Dialog>
  )
}

function capitalise(s: string) {
  return s.charAt(0).toUpperCase() + s.slice(1)
}
