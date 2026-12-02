import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button, Dialog, EmptyState, Input, PageHeader, Panel, Select, StatusDot, Table, type Column } from '../components'
import { IconAudit, IconRefresh, IconSearch } from '../icons'
import { api } from '../lib/api'
import { actionLabel, isWarning } from '../lib/audit'
import { formatDateTime, relativeTime } from '../lib/format'
import { qk } from '../lib/queries'
import type { AuditEntry } from '../lib/types'

export function Audit() {
  const [limit, setLimit] = useState(200)
  const [filter, setFilter] = useState('')
  const [open, setOpen] = useState<AuditEntry | null>(null)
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
        actions={<Button icon={IconRefresh} onClick={() => q.refetch()} loading={q.isFetching && !q.isPending}>Refresh</Button>}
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
