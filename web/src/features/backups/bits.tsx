import { Link } from 'react-router'
import { Badge, EmptyState, Table, type Column } from '../../components'
import { IconCloud } from '../../icons'
import { formatDateTime, relativeTime } from '../../lib/format'
import { formatBytes } from '../../lib/pods'
import { KIND_LABEL, type Run } from '../../lib/backups'

export function RunStatusBadge({ run }: { run: Run }) {
  if (run.status === 'running') return <Badge tone="accent">Running</Badge>
  if (run.status === 'failed') return <Badge tone="danger">Failed</Badge>
  return <Badge tone="success">{run.kind === 'verify' ? 'Verified' : 'OK'}</Badge>
}

function duration(r: Run): string {
  if (!r.finishedAt) return ''
  const s = Math.max(1, Math.round((Date.parse(r.finishedAt) - Date.parse(r.startedAt)) / 1000))
  return s < 90 ? `${s} s` : s < 5400 ? `${Math.round(s / 60)} min` : `${(s / 3600).toFixed(1)} h`
}

export function runDetails(r: Run): string {
  if (r.status === 'running') return r.message || 'Starting…'
  if (r.status === 'failed') return r.error || 'Failed'
  if (r.kind === 'backup') {
    const parts = [`${formatBytes(r.bytes ?? 0)} in ${r.files ?? 0} files`, `${formatBytes(r.added ?? 0)} uploaded`]
    if (r.app) parts.push(r.app)
    if (r.message) parts.push(r.message)
    return parts.join(' · ')
  }
  return r.message || ''
}

export function RunsTable({ runs, loading, showPod }: { runs?: Run[]; loading?: boolean; showPod?: boolean }) {
  const cols: Column<Run>[] = [
    {
      key: 'what',
      header: 'Activity',
      primary: true,
      render: (r) => (
        <div style={{ minWidth: 0 }}>
          <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
            <RunStatusBadge run={r} />
            <span style={{ fontWeight: 550 }} className="truncate">
              {KIND_LABEL[r.kind]}
              {showPod && (
                <>
                  {' of '}
                  <Link to={`/pods/${encodeURIComponent(r.pod)}?tab=backups`}>{r.pod}</Link>
                </>
              )}
              {r.kind === 'restore' && r.target && r.target !== r.pod && <> → {r.target}</>}
            </span>
            {r.trigger === 'schedule' && <Badge>Scheduled</Badge>}
          </div>
          <div className={r.status === 'failed' ? 'field__error' : 'muted'} style={{ fontSize: 12.5, whiteSpace: 'normal' }}>
            {runDetails(r)}
          </div>
        </div>
      ),
    },
    {
      key: 'when',
      header: 'When',
      render: (r) => (
        <div title={formatDateTime(r.startedAt)}>
          <div>{relativeTime(r.startedAt)}</div>
          {r.finishedAt && (
            <div className="muted" style={{ fontSize: 12 }}>
              took {duration(r)}
            </div>
          )}
        </div>
      ),
    },
  ]
  return (
    <Table
      caption="Backup activity"
      columns={cols}
      rows={runs}
      loading={loading}
      rowKey={(r) => r.id}
      empty={<EmptyState compact icon={IconCloud} title="Nothing yet" description="Backups, restores and test restores show up here." />}
    />
  )
}
