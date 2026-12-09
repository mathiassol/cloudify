import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button, Dialog, EmptyState, Field, Input, PageHeader, Panel, Select, StatusDot, Table, type Column } from '../components'
import { IconAudit, IconDownload, IconRefresh, IconSearch } from '../icons'
import { API_BASE, api } from '../lib/api'
import { actionLabel, isWarning } from '../lib/audit'
import { formatDateTime, relativeTime } from '../lib/format'
import { qk } from '../lib/queries'
import type { AuditEntry } from '../lib/types'

export function Audit() {
  const [limit, setLimit] = useState(200)
  const [filter, setFilter] = useState('')
  const [open, setOpen] = useState<AuditEntry | null>(null)
  const [exporting, setExporting] = useState(false)
  const q = useQuery({
    queryKey: [...qk.audit, limit],
    queryFn: () => api<{ entries: AuditEntry[] }>('/audit', { query: { limit } }).then((r) => r.entries ?? []),
  })

  const rows = useMemo(() => {
    const f = filter.trim().toLowerCase()
    if (!f || !q.data) return q.data
    return q.data.filter((e) =>
      [e.actor, e.action, actionLabel(e.action), e.target, e.ip, e.node].some((v) => v && v.toLowerCase().includes(f)),
    )
  }, [q.data, filter])

  const columns: Column<AuditEntry>[] = [
    {
      key: 'time',
      header: 'When',
      render: (e) => (
        <span className="muted tnum" title={formatDateTime(e.time)} style={{ whiteSpace: 'nowrap' }}>
          {relativeTime(e.time)}
        </span>
      ),
    },
    {
      key: 'action',
      header: 'Event',
      primary: true,
      render: (e) => (
        <div style={{ minWidth: 0 }}>
          <StatusDot tone={isWarning(e) ? 'warning' : 'neutral'} label={<span style={{ fontWeight: 550 }}>{actionLabel(e.action)}</span>} />
          {e.target && (
            <div className="muted truncate" style={{ fontSize: 12.5, paddingLeft: 15, maxWidth: 360 }}>
              {e.target}
            </div>
          )}
        </div>
      ),
    },
    { key: 'actor', header: 'By', render: (e) => e.actor || <span className="subtle">System</span> },
    { key: 'ip', header: 'IP', hideOnMobile: true, render: (e) => <span className="mono muted">{e.ip || ''}</span> },
    { key: 'node', header: 'Node', hideOnMobile: true, render: (e) => <span className="mono muted">{e.node || ''}</span> },
  ]

  return (
    <>
      <PageHeader
        title="Audit log"
        description="Security-relevant events across every node: sign-ins, permission changes, tokens and more."
        actions={
          <>
            <Button icon={IconDownload} onClick={() => setExporting(true)}>
              Export
            </Button>
            <Button icon={IconRefresh} onClick={() => q.refetch()} loading={q.isFetching && !q.isPending}>
              Refresh
            </Button>
          </>
        }
      />
      <div className="toolbar">
        <div className="input-wrap toolbar__search">
          <span className="input-wrap__icon" aria-hidden>
            <IconSearch size={18} />
          </span>
          <Input placeholder="Filter by user, event, target or IP" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Filter events" />
        </div>
        <Select value={limit} onChange={(e) => setLimit(Number(e.target.value))} aria-label="Number of events" style={{ width: 'auto' }}>
          <option value={200}>Last 200</option>
          <option value={500}>Last 500</option>
          <option value={1000}>Last 1000</option>
        </Select>
      </div>
      <Panel flush>
        <Table
          caption="Audit events"
          columns={columns}
          rows={rows}
          loading={q.isPending}
          rowKey={(e) => e.id}
          onRowClick={setOpen}
          empty={<EmptyState icon={IconAudit} title={filter ? 'No matching events' : 'No events yet'} description={filter ? 'Try a different filter.' : undefined} />}
        />
      </Panel>
      {exporting && <ExportDialog onClose={() => setExporting(false)} />}
      <Dialog open={!!open} onClose={() => setOpen(null)} title={open ? actionLabel(open.action) : ''} description={open ? formatDateTime(open.time) : undefined}>
        {open && (
          <dl className="kv">
            <dt>Event</dt>
            <dd className="mono">{open.action}</dd>
            <dt>By</dt>
            <dd>{open.actor || 'System'}</dd>
            {open.target && (
              <>
                <dt>Target</dt>
                <dd>{open.target}</dd>
              </>
            )}
            <dt>IP</dt>
            <dd className="mono">{open.ip || 'Unknown'}</dd>
            <dt>Node</dt>
            <dd className="mono">{open.node || 'Unknown'}</dd>
            {open.details && Object.keys(open.details).length > 0 && (
              <>
                <dt>Details</dt>
                <dd>
                  <pre className="code-block">{JSON.stringify(open.details, null, 2)}</pre>
                </dd>
              </>
            )}
          </dl>
        )}
      </Dialog>
    </>
  )
}

/** Download the audit log as CSV or NDJSON, for archiving or a SIEM. */
function ExportDialog({ onClose }: { onClose: () => void }) {
  const [since, setSince] = useState('30d')
  const [format, setFormat] = useState('csv')
  const [target, setTarget] = useState('')
  const params = new URLSearchParams({ format })
  if (since) params.set('since', since)
  if (target.trim()) params.set('target', target.trim())
  return (
    <Dialog
      open
      onClose={onClose}
      title="Export the audit log"
      description="Up to 100 000 events, newest first. CSV opens in a spreadsheet; NDJSON (one JSON object per line) suits log tools."
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Close
          </Button>
          <a className="btn btn--primary" href={`${API_BASE}/audit?${params}`} download onClick={() => setTimeout(onClose, 300)}>
            <IconDownload size={18} /> Download
          </a>
        </>
      }
    >
      <div className="form-grid">
        <Field label="Period">
          <Select value={since} onChange={(e) => setSince(e.target.value)}>
            <option value="24h">Last 24 hours</option>
            <option value="7d">Last 7 days</option>
            <option value="30d">Last 30 days</option>
            <option value="365d">Last year</option>
            <option value="">Everything</option>
          </Select>
        </Field>
        <Field label="Format">
          <Select value={format} onChange={(e) => setFormat(e.target.value)}>
            <option value="csv">CSV</option>
            <option value="ndjson">NDJSON</option>
          </Select>
        </Field>
      </div>
      <Field label="Only about" optional hint="A target such as pod:web, or project:shop for a project with its environments and pods.">
        <Input mono value={target} onChange={(e) => setTarget(e.target.value)} placeholder="project:shop" />
      </Field>
    </Dialog>
  )
}
