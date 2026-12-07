import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { EmptyState, Panel, Segmented } from '../../components'
import { TimeChart, type TimePoint } from '../../components/TimeChart'
import { IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatBytes } from '../../lib/pods'

type RangeKey = '1h' | '24h' | '7d' | '30d'

interface History {
  range: string
  step: number
  now: number
  cpus?: number
  series: Record<string, TimePoint[]>
}

const RANGES: { key: RangeKey; label: string; seconds: number }[] = [
  { key: '1h', label: '1 hour', seconds: 3600 },
  { key: '24h', label: '24 hours', seconds: 86400 },
  { key: '7d', label: '7 days', seconds: 7 * 86400 },
  { key: '30d', label: '30 days', seconds: 30 * 86400 },
]

const pct = (v: number) => `${v < 10 ? v.toFixed(1) : Math.round(v)}%`
const rate = (v: number) => `${formatBytes(v)}/s`
const cores = (v: number) => (v < 0.1 ? `${Math.round(v * 1000) / 10}%` : `${v.toFixed(2)} cores`)
const last = (s?: TimePoint[]) => (s && s.length ? s[s.length - 1].v : undefined)

/** CPU, memory, disk and network history of a server or a pod. */
export function MetricsPanel({
  kind,
  id,
  title = 'Usage history',
  flush,
  diskBudgetGB,
}: {
  kind: 'node' | 'pod'
  id: string
  title?: string
  flush?: boolean
  /** A container pod's disk budget, drawn on its volumes chart. */
  diskBudgetGB?: number
}) {
  const [range, setRange] = useState<RangeKey>('24h')
  const q = useQuery({
    queryKey: ['metrics', kind, id, range],
    queryFn: () => api<History>(`/metrics/${kind === 'node' ? 'nodes' : 'pods'}/${encodeURIComponent(id)}`, { query: { range } }),
    refetchInterval: range === '1h' ? 30_000 : 120_000,
  })
  const h = q.data
  const span = RANGES.find((r) => r.key === range)!.seconds
  const to = h?.now ?? Math.floor(Date.now() / 1000)
  const from = to - span
  const s = h?.series ?? {}
  const common = { from, to, step: h?.step ?? 60 }

  const body = q.isError ? (
    <EmptyState compact icon={IconWarning} title="Could not load the history" description={errorMessage(q.error)} />
  ) : kind === 'node' ? (
    <div className="charts-grid">
      <TimeChart title="CPU" {...common} yMax={100} format={pct} series={[{ key: 'cpu', label: 'CPU', points: s.cpu ?? [], color: 'var(--chart-1)' }]} />
      <TimeChart
        title="Memory"
        {...common}
        format={(v) => formatBytes(v)}
        reference={last(s.memTotal) ? { value: last(s.memTotal)!, label: `total ${formatBytes(last(s.memTotal)!)}` } : undefined}
        series={[{ key: 'mem', label: 'Memory', points: s.mem ?? [], color: 'var(--chart-1)' }]}
      />
      <TimeChart
        title="Disk"
        {...common}
        format={(v) => formatBytes(v)}
        reference={last(s.diskTotal) ? { value: last(s.diskTotal)!, label: `size ${formatBytes(last(s.diskTotal)!)}` } : undefined}
        series={[{ key: 'disk', label: 'Disk', points: s.disk ?? [], color: 'var(--chart-1)' }]}
      />
      <TimeChart
        title="Network"
        {...common}
        format={rate}
        series={[
          { key: 'rx', label: 'In', points: s.rx ?? [], color: 'var(--chart-1)' },
          { key: 'tx', label: 'Out', points: s.tx ?? [], color: 'var(--chart-2)' },
        ]}
      />
    </div>
  ) : (
    <div className="charts-grid">
      <TimeChart title="CPU" {...common} format={cores} series={[{ key: 'cpu', label: 'CPU', points: s.cpu ?? [], color: 'var(--chart-1)' }]} />
      <TimeChart
        title="Memory"
        {...common}
        format={(v) => formatBytes(v)}
        reference={last(s.memLimit) ? { value: last(s.memLimit)!, label: `limit ${formatBytes(last(s.memLimit)!)}` } : undefined}
        series={[{ key: 'mem', label: 'Memory', points: s.mem ?? [], color: 'var(--chart-1)' }]}
      />
      {(s.rx?.length ?? 0) > 0 && (
        <TimeChart
          title="Network"
          {...common}
          format={rate}
          series={[
            { key: 'rx', label: 'In', points: s.rx ?? [], color: 'var(--chart-1)' },
            { key: 'tx', label: 'Out', points: s.tx ?? [], color: 'var(--chart-2)' },
          ]}
        />
      )}
      {(s.disk?.length ?? 0) > 0 && (
        <TimeChart
          title="Volumes"
          {...common}
          format={(v) => formatBytes(v)}
          reference={diskBudgetGB ? { value: diskBudgetGB * 2 ** 30, label: `budget ${diskBudgetGB} GB` } : undefined}
          series={[{ key: 'disk', label: 'Volumes', points: s.disk ?? [], color: 'var(--chart-1)' }]}
        />
      )}
    </div>
  )

  return (
    <Panel
      title={title}
      flush={flush}
      actions={<Segmented label="Time range" value={range} onChange={setRange} options={RANGES.map((r) => ({ key: r.key, label: r.label }))} />}
    >
      {q.isPending ? <div className="muted" style={{ fontSize: 13 }}>Loading…</div> : body}
    </Panel>
  )
}
