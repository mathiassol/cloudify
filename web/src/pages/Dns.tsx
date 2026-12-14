import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  CopyButton,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  PageHeader,
  Panel,
  Segmented,
  Select,
  Table,
  useConfirm,
  useToast,
  type Column,
  type Tone,
} from '../components'
import { dnsValue } from '../features/endpoints/EndpointsPanel'
import { IconAdd, IconCloud, IconDNS, IconMore, IconSearch, IconTrash, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import type { DNSOwner, DNSRecordView } from '../lib/workloads'

type Filter = 'all' | 'cloudify' | 'leftover' | 'other'

const OWNER: Record<string, { label: string; tone: Tone }> = {
  console: { label: 'Console', tone: 'accent' },
  endpoint: { label: 'Endpoint', tone: 'success' },
  relay: { label: 'Mesh relay', tone: 'neutral' },
  orphan: { label: 'Leftover', tone: 'warning' },
  '': { label: 'Not Cloudify', tone: 'neutral' },
}

const isProtected = (o: DNSOwner) => o === 'console' || o === 'endpoint' || o === 'relay'

interface ZonesResult {
  configured: boolean
  zones: { id: string; name: string }[]
  consoleZone?: string
}

/** DNS records of the cluster's Cloudflare zones, with what Cloudify owns. */
export function Dns() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const zones = useQuery({ queryKey: ['dns', 'zones'], queryFn: () => api<ZonesResult>('/dns') })
  const [zone, setZone] = useState('')
  const [filter, setFilter] = useState<Filter>('all')
  const [search, setSearch] = useState('')
  const [adding, setAdding] = useState(false)

  useEffect(() => {
    const z = zones.data?.zones
    if (!zone && z?.length) setZone(z.find((x) => x.name === zones.data?.consoleZone)?.id ?? z[0].id)
  }, [zones.data, zone])

  const records = useQuery({
    queryKey: ['dns', 'records', zone],
    queryFn: () => api<{ records: DNSRecordView[] }>(`/dns/${encodeURIComponent(zone)}`),
    enabled: !!zone,
  })
  const all = records.data?.records ?? []
  const leftovers = all.filter((r) => r.owner === 'orphan')
  const shown = useMemo(() => {
    const q = search.trim().toLowerCase()
    return all.filter((r) => {
      if (filter === 'cloudify' && (r.owner === '' || r.owner === 'orphan')) return false
      if (filter === 'leftover' && r.owner !== 'orphan') return false
      if (filter === 'other' && r.owner !== '') return false
      return !q || r.name.includes(q) || dnsValue(r).toLowerCase().includes(q) || r.type.toLowerCase() === q
    })
  }, [all, filter, search])

  const refresh = () => qc.invalidateQueries({ queryKey: ['dns', 'records', zone] })
  const cleanup = useMutation({
    mutationFn: () => api<{ removed: string[] }>(`/dns/${encodeURIComponent(zone)}/cleanup`, { method: 'POST' }),
    onSuccess: (r) => {
      refresh()
      toast.success(`Removed ${r.removed.length} leftover record${r.removed.length === 1 ? '' : 's'}`)
    },
    onError: (e) => toast.error(e, 'Clean-up failed'),
  })

  const remove = (r: DNSRecordView) =>
    confirm({
      title: `Delete ${r.type} ${r.name}?`,
      description:
        r.owner === 'orphan'
          ? 'Cloudify made this record for something that no longer exists.'
          : 'Cloudify did not create this record. Anything that relies on it stops resolving.',
      confirmLabel: 'Delete record',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/dns/${encodeURIComponent(zone)}/records/${encodeURIComponent(r.id)}`, { method: 'DELETE' })
        refresh()
        toast.success('Record deleted', `${r.type} ${r.name}`)
      },
    })

  if (zones.data && !zones.data.configured)
    return (
      <div className="stack" style={{ ['--gap' as string]: '24px' }}>
        <Header />
        <Panel>
          <EmptyState
            icon={IconCloud}
            title="Connect Cloudflare first"
            description="DNS records live in your Cloudflare account. Connect it in settings to see and manage them here."
            actions={
              <Link to="/settings" className="btn">
                <span className="btn__label">Open settings</span>
              </Link>
            }
          />
        </Panel>
      </div>
    )

  const columns: Column<DNSRecordView>[] = [
    {
      key: 'name',
      header: 'Name',
      primary: true,
      render: (r) => (
        <div style={{ minWidth: 0 }}>
          <div className="mono truncate">{r.name}</div>
          {r.label && r.owner !== '' && <div className="muted truncate" style={{ fontSize: 12 }}>{r.label}</div>}
        </div>
      ),
    },
    { key: 'type', header: 'Type', render: (r) => <Badge mono>{r.type}</Badge> },
    {
      key: 'value',
      header: 'Value',
      render: (r) => (
        <div className="row" style={{ ['--gap' as string]: '6px', flexWrap: 'nowrap', minWidth: 0 }}>
          <span className="mono truncate" style={{ fontSize: 12.5 }} title={dnsValue(r)}>
            {dnsValue(r)}
            {r.type === 'MX' && r.priority !== undefined && <span className="muted"> · priority {r.priority}</span>}
          </span>
          {r.proxied && <Badge tone="accent">Proxied</Badge>}
        </div>
      ),
    },
    {
      key: 'owner',
      header: 'Managed by',
      render: (r) => {
        const o = OWNER[r.owner] ?? OWNER['']
        return <Badge tone={o.tone}>{o.label}</Badge>
      },
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (r) => (
        <div className="row" style={{ ['--gap' as string]: '2px', flexWrap: 'nowrap' }}>
          <CopyButton value={dnsValue(r)} label="Copy value" />
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${r.name}`} />}
            items={[
              isProtected(r.owner)
                ? {
                    label: r.owner === 'endpoint' ? 'In use: remove the endpoint instead' : 'In use by Cloudify',
                    icon: IconTrash,
                    disabled: true,
                    onSelect: () => {},
                  }
                : { label: 'Delete record', icon: IconTrash, danger: true, onSelect: () => remove(r) },
            ]}
          />
        </div>
      ),
    },
  ]

  return (
    <div className="stack" style={{ ['--gap' as string]: '24px' }}>
      <Header />
      {leftovers.length > 0 && (
        <Callout
          tone="warning"
          icon={IconWarning}
          title={`${leftovers.length} leftover record${leftovers.length === 1 ? '' : 's'}`}
        >
          <div className="row row--between">
            <span>
              Cloudify created {leftovers.length === 1 ? 'this record' : 'these records'} for things that no longer exist. They
              can block new endpoints on the same names.
            </span>
            <Button size="sm" loading={cleanup.isPending} onClick={() => cleanup.mutate()}>
              Clean up
            </Button>
          </div>
        </Callout>
      )}
      <Panel flush>
        <div className="dns-toolbar">
          {(zones.data?.zones.length ?? 0) > 1 && (
            <div className="dns-toolbar__zone">
              <Select value={zone} onChange={(e) => setZone(e.target.value)} aria-label="Domain">
                {zones.data?.zones.map((z) => (
                  <option key={z.id} value={z.id}>
                    {z.name}
                  </option>
                ))}
              </Select>
            </div>
          )}
          <div className="dns-toolbar__search">
            <IconSearch size={16} className="muted" />
            <Input value={search} onChange={(e) => setSearch(e.target.value)} placeholder="Search names and values" aria-label="Search records" />
          </div>
          <Button size="sm" icon={IconAdd} onClick={() => setAdding(true)} disabled={!zone}>
            Add record
          </Button>
          <Segmented<Filter>
            label="Show"
            value={filter}
            onChange={setFilter}
            options={[
              { key: 'all', label: 'All' },
              { key: 'cloudify', label: 'Cloudify' },
              { key: 'leftover', label: 'Leftovers' },
              { key: 'other', label: 'Other' },
            ]}
          />
        </div>
        {records.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load records" description={errorMessage(records.error)} />
        ) : (
          <Table
            caption="DNS records"
            columns={columns}
            rows={zone ? shown : undefined}
            loading={zones.isPending || records.isPending}
            rowKey={(r) => r.id}
            empty={<EmptyState compact icon={IconDNS} title="No records" description={search || filter !== 'all' ? 'Nothing matches this filter.' : 'This domain has no DNS records.'} />}
          />
        )}
      </Panel>
      {adding && (
        <AddRecordDialog
          zone={zone}
          zoneName={zones.data?.zones.find((z) => z.id === zone)?.name ?? ''}
          onClose={() => setAdding(false)}
          onAdded={(r) => (setAdding(false), refresh(), toast.success('Record added', `${r.type} ${r.name}`))}
        />
      )}
      {confirmNode}
    </div>
  )
}

const ADDABLE = ['TXT', 'MX', 'CNAME', 'A', 'AAAA'] as const

/** Adds a record by hand (mail, domain verification, …). DNS only unless proxied. */
function AddRecordDialog({ zone, zoneName, onClose, onAdded }: { zone: string; zoneName: string; onClose: () => void; onAdded: (r: DNSRecordView) => void }) {
  const [type, setType] = useState<(typeof ADDABLE)[number]>('TXT')
  const [name, setName] = useState('@')
  const [content, setContent] = useState('')
  const [priority, setPriority] = useState('10')
  const [proxied, setProxied] = useState(false)
  const save = useMutation({
    mutationFn: () =>
      api<{ record: DNSRecordView }>(`/dns/${encodeURIComponent(zone)}/records`, {
        method: 'POST',
        body: { type, name: name.trim(), content: content.trim(), proxied: type === 'TXT' || type === 'MX' ? false : proxied, ...(type === 'MX' ? { priority: Number(priority) } : {}) },
      }),
    onSuccess: (r) => onAdded(r.record),
  })
  return (
    <Dialog
      open
      wide
      title={`Add a record to ${zoneName}`}
      description="For mail (SPF, DKIM, DMARC, MX), domain verification and the like. Records you add are yours: Cloudify does not change them."
      onClose={() => !save.isPending && onClose()}
      dismissible={!save.isPending}
      onSubmit={() => save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!content.trim()}>
            Add record
          </Button>
        </>
      }
    >
      <div className="stack">
        {save.isError && <Callout tone="danger" icon={IconWarning}>{errorMessage(save.error)}</Callout>}
        <div className="form-grid">
          <Field label="Type">
            <Select value={type} onChange={(e) => setType(e.target.value as (typeof ADDABLE)[number])}>
              {ADDABLE.map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="Name" hint={`@ for ${zoneName} itself, or a name such as _dmarc`}>
            <Input mono value={name} onChange={(e) => setName(e.target.value)} required />
          </Field>
        </div>
        <Field label={type === 'MX' ? 'Mail server' : type === 'CNAME' ? 'Target name' : type === 'TXT' ? 'Value' : 'Address'}>
          <Input mono value={content} onChange={(e) => setContent(e.target.value)} required spellCheck={false} />
        </Field>
        {type === 'MX' && (
          <Field label="Priority" hint="Lower is preferred.">
            <Input type="number" min={0} max={65535} value={priority} onChange={(e) => setPriority(e.target.value)} />
          </Field>
        )}
        {(type === 'A' || type === 'AAAA' || type === 'CNAME') && (
          <label className="row" style={{ ['--gap' as string]: '8px', fontSize: 13.5 }}>
            <input type="checkbox" checked={proxied} onChange={(e) => setProxied(e.target.checked)} />
            Through Cloudflare (proxied)
          </label>
        )}
      </div>
    </Dialog>
  )
}

function Header() {
  return (
    <PageHeader
      title="DNS"
      description="Records in your Cloudflare domains. Records that Cloudify manages are marked and protected; leftovers from deleted endpoints can be cleaned up."
    />
  )
}
