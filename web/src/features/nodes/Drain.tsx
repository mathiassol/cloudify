import { useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Callout, Dialog, SkeletonText, useToast } from '../../components'
import { IconInfo, IconRoute, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatBytes, wk } from '../../lib/pods'
import type { NodeView } from '../../lib/workloads'

export interface Drain {
  node: string
  state: 'running' | 'done' | 'failed'
  current?: string
  moved?: string[]
  failed?: string[]
  startedAt: string
  finishedAt?: string
}

interface DrainStep {
  pods: string[]
  toName?: string
  bytes: number
  error?: string
}

/** A server's latest drain (polled while it runs). Only asked for cordoned servers. */
export function useDrain(node: NodeView) {
  return useQuery({
    queryKey: ['drain', node.id],
    queryFn: () => api<{ drain: Drain | null }>(`/nodes/${encodeURIComponent(node.id)}/drain`).then((r) => r.drain),
    enabled: !!node.cordoned,
    refetchInterval: (q) => (q.state.data?.state === 'running' ? 2_000 : false),
  })
}

/** The progress line on a server card while it drains, or what a finished drain left behind. */
export function DrainStatus({ node }: { node: NodeView }) {
  const d = useDrain(node).data
  if (!d || !node.cordoned) return null
  if (d.state === 'running')
    return (
      <Callout tone="accent" icon={IconRoute} title="Moving pods away">
        {d.current ? `Moving ${d.current}` : 'Planning'}… {d.moved?.length ? `${d.moved.length} moved so far.` : ''}
      </Callout>
    )
  if (d.failed?.length)
    return (
      <Callout tone="warning" icon={IconWarning} title="Some pods could not move">
        {d.failed.join('; ')}
      </Callout>
    )
  return null
}

/** Server → Move all pods away. */
export function DrainDialog({ node, onClose }: { node: NodeView; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [started, setStarted] = useState(false)
  const [busy, setBusy] = useState(false)
  const path = `/nodes/${encodeURIComponent(node.id)}/drain`
  const plan = useQuery({
    queryKey: ['drain-plan', node.id],
    queryFn: () => api<{ plan: DrainStep[] | null }>(path, { method: 'POST', body: { dryRun: true } }).then((r) => r.plan ?? []),
    enabled: !started,
    retry: false,
  })
  const status = useQuery({
    queryKey: ['drain', node.id],
    queryFn: () => api<{ drain: Drain | null }>(path).then((r) => r.drain),
    enabled: started,
    refetchInterval: (q) => (q.state.data && q.state.data.state !== 'running' ? false : 1_500),
  })
  const d = started ? status.data : null
  const done = !!d && d.state !== 'running'

  useEffect(() => {
    if (!done) return
    qc.invalidateQueries({ queryKey: wk.pods })
    qc.invalidateQueries({ queryKey: wk.nodes })
    if (!d?.failed?.length) {
      toast.success('Server drained', `${d?.moved?.length ?? 0} pods moved off ${node.name}.`)
      onClose()
    }
  }, [done]) // eslint-disable-line react-hooks/exhaustive-deps

  const steps = plan.data ?? []
  const blocked = steps.filter((s) => s.error)
  const total = steps.reduce((a, s) => a + s.bytes, 0)
  return (
    <Dialog
      open
      wide
      onClose={() => !busy && onClose()}
      dismissible={!busy}
      title={`Move all pods off ${node.name}`}
      description="The server stops taking new pods, then its pods move one group at a time to the server with the most free memory. Each pod is down while its data copies. Afterwards it is safe to update, resize or remove the server."
      onSubmit={async () => {
        setBusy(true)
        try {
          await api(path, { method: 'POST', body: {} })
          setStarted(true)
          qc.invalidateQueries({ queryKey: wk.nodes })
        } catch (e) {
          toast.error(e, 'Could not start')
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            {started && !done ? 'Close (keeps going)' : started ? 'Close' : 'Cancel'}
          </Button>
          {!started && (
            <Button type="submit" variant="primary" icon={IconRoute} disabled={!plan.data || steps.length === 0} loading={busy}>
              Move {steps.length - blocked.length || ''} pod group{steps.length - blocked.length === 1 ? '' : 's'}
            </Button>
          )}
        </>
      }
    >
      <div className="stack">
        {plan.isPending && !started && <SkeletonText lines={3} />}
        {plan.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(plan.error)}
          </Callout>
        )}
        {!started && plan.data && steps.length === 0 && <p className="muted">No pods run on this server.</p>}
        {!started && steps.length > 0 && (
          <>
            <ul className="stack" style={{ ['--gap' as string]: '6px', fontSize: 13, paddingLeft: 0, listStyle: 'none' }}>
              {steps.map((s) => (
                <li key={s.pods[0]} className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
                  <span className="mono truncate grow">{s.pods.join(', ')}</span>
                  {s.error ? <span className="text-danger">{s.error}</span> : <span className="muted">→ {s.toName}, {formatBytes(s.bytes)}</span>}
                </li>
              ))}
            </ul>
            <Callout tone="accent" icon={IconInfo}>
              {formatBytes(total)} of data to copy in all.
              {blocked.length > 0 && ` ${blocked.length} group${blocked.length === 1 ? '' : 's'} cannot move and will stay.`}
            </Callout>
          </>
        )}
        {started && !done && (
          <Callout tone="accent" icon={IconRoute} title="Moving pods">
            {d?.current ? `Moving ${d.current}` : 'Starting'}… {d?.moved?.length ? `${d.moved.length} moved so far.` : ''}
          </Callout>
        )}
        {done && d?.failed?.length ? (
          <Callout tone="warning" icon={IconWarning} title={`${d.moved?.length ?? 0} pods moved; some could not`}>
            {d.failed.join('; ')}
          </Callout>
        ) : null}
      </div>
    </Dialog>
  )
}
