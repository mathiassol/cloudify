import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  CopyButton,
  Field,
  Input,
  Menu,
  Panel,
  Select,
  Switch,
  Table,
  Textarea,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import { IconCheck, IconClose, IconMore, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatMB } from '../../lib/pods'
import { relativeTime } from '../../lib/format'

export interface SetupToken {
  id: string
  name?: string
  script: boolean
  createdAt: string
  expiresAt: string
  maxUses: number
  uses: number
  nodes?: string[]
  requireApproval?: boolean
  active: boolean
  revoked?: boolean
}

export interface PendingJoin {
  id: string
  name: string
  tokenName?: string
  ip?: string
  cpu?: string
  memoryMB?: number
  os?: string
  createdAt: string
}

const MAX_SCRIPT = 10000

/** The "Provider setup script" tab of the Add server dialog. */
export function SetupScriptForm() {
  const qc = useQueryClient()
  const [name, setName] = useState('')
  const [days, setDays] = useState('7')
  const [uses, setUses] = useState('5')
  const [approval, setApproval] = useState(false)
  const create = useMutation({
    mutationFn: () =>
      api<{ script: string; scriptLength: number; expiresAt: string }>('/cluster/join-tokens', {
        method: 'POST',
        body: { script: true, name: name.trim(), expiresInMinutes: Number(days) * 24 * 60, maxUses: Number(uses), requireApproval: approval },
      }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['setup-tokens'] }),
  })

  if (create.data)
    return (
      <div className="stack">
        <Field label="Setup script" hint={`${create.data.scriptLength.toLocaleString()} of ${MAX_SCRIPT.toLocaleString()} characters`}>
          <Textarea className="mono setup-script" rows={12} readOnly value={create.data.script} onFocus={(e) => e.currentTarget.select()} />
        </Field>
        <div className="row row--between">
          <CopyButton value={create.data.script} label="Copy script" />
          <Button size="sm" variant="ghost" onClick={() => create.reset()}>
            Create another
          </Button>
        </div>
        <Callout title="Where to paste it">
          <ul className="dns-conflicts">
            <li>
              Your provider’s <strong>custom script</strong>, <strong>post-install script</strong> or <strong>cloud-init / user data</strong> field
              when ordering or reinstalling a server with Debian 12+ or Ubuntu 22.04+.
            </li>
            <li>The server installs Cloudify and joins on its first boot, then appears on this page.</li>
            <li>
              Progress on the new server: <code>/var/log/cloudify-setup.log</code>.
            </li>
            <li>
              Valid until {new Date(create.data.expiresAt).toLocaleDateString()}.
              {approval ? ' Each server waits for your approval here.' : ''} You can revoke it at any time below.
            </li>
          </ul>
        </Callout>
      </div>
    )

  return (
    <div className="stack">
      <p className="muted" style={{ margin: 0 }}>
        For hosting providers that run a script while setting up a server (Hetzner, Scaleway, OVH, cloud-init and others). Paste it once and
        every server you order with it joins this cluster by itself.
      </p>
      {create.isError && (
        <Callout tone="danger" icon={IconWarning} title="Could not create the script">
          {errorMessage(create.error)}
        </Callout>
      )}
      <Field label="Name" optional hint="Helps you recognise it later, e.g. the provider.">
        <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Hetzner" />
      </Field>
      <div className="form-grid">
        <Field label="Valid for">
          <Select value={days} onChange={(e) => setDays(e.target.value)}>
            <option value="1">1 day</option>
            <option value="7">7 days</option>
            <option value="30">30 days</option>
            <option value="90">90 days</option>
          </Select>
        </Field>
        <Field label="Servers">
          <Select value={uses} onChange={(e) => setUses(e.target.value)}>
            <option value="1">1 server</option>
            <option value="3">Up to 3</option>
            <option value="5">Up to 5</option>
            <option value="10">Up to 10</option>
            <option value="-1">No limit</option>
          </Select>
        </Field>
      </div>
      <Switch
        checked={approval}
        onChange={setApproval}
        label="Ask me to approve each server"
        description="The server waits until you approve it here. Use this when the script is stored somewhere others can read, such as a shared provider account."
      />
      <Callout tone="neutral" icon={IconWarning}>
        Anyone who has the script can add a server to your cluster until it expires or is used up. Keep it as private as a password.
      </Callout>
      <div>
        <Button variant="primary" loading={create.isPending} onClick={() => create.mutate()}>
          Create setup script
        </Button>
      </div>
    </div>
  )
}

/** Servers waiting for approval (shown on the Nodes page when there are any). */
export function PendingJoins() {
  const qc = useQueryClient()
  const toast = useToast()
  const q = useQuery({
    queryKey: ['join-requests'],
    queryFn: () => api<{ requests: PendingJoin[] }>('/cluster/join-requests').then((r) => r.requests),
    refetchInterval: 10000,
  })
  const decide = useMutation({
    mutationFn: ({ id, approve }: { id: string; approve: boolean }) =>
      api(`/cluster/join-requests/${encodeURIComponent(id)}/${approve ? 'approve' : 'deny'}`, { method: 'POST' }),
    onSuccess: (_, v) => {
      qc.invalidateQueries({ queryKey: ['join-requests'] })
      qc.invalidateQueries({ queryKey: ['nodes'] })
      toast.success(v.approve ? 'Approved: the server is joining' : 'Denied')
    },
    onError: (e) => toast.error(e, 'Could not decide'),
  })
  if (!q.data?.length) return null
  return (
    <Panel padded className="mb-16">
      <div className="stack" style={{ ['--gap' as string]: '12px' }}>
        <div style={{ fontWeight: 600 }}>
          {q.data.length === 1 ? 'A server wants to join' : `${q.data.length} servers want to join`}
        </div>
        {q.data.map((p) => (
          <div key={p.id} className="row row--between pending-join">
            <div style={{ minWidth: 0 }}>
              <div style={{ fontWeight: 550 }}>{p.name}</div>
              <div className="muted" style={{ fontSize: 13 }}>
                {[p.ip, p.os, p.cpu, p.memoryMB ? formatMB(p.memoryMB) + ' RAM' : '', p.tokenName ? `via “${p.tokenName}”` : '', relativeTime(p.createdAt)]
                  .filter(Boolean)
                  .join(' · ')}
              </div>
            </div>
            <div className="row">
              <Button size="sm" variant="ghost" icon={IconClose} onClick={() => decide.mutate({ id: p.id, approve: false })}>
                Deny
              </Button>
              <Button size="sm" variant="primary" icon={IconCheck} onClick={() => decide.mutate({ id: p.id, approve: true })}>
                Approve
              </Button>
            </div>
          </div>
        ))}
      </div>
    </Panel>
  )
}

/** Active and recent setup scripts with their use and a revoke action. */
export function SetupScripts() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const q = useQuery({
    queryKey: ['setup-tokens'],
    queryFn: () => api<{ tokens: SetupToken[] }>('/cluster/join-tokens').then((r) => r.tokens.filter((t) => t.script)),
  })
  if (!q.data?.length) return null
  const revoke = (t: SetupToken) =>
    confirm({
      title: `Revoke ${t.name || 'this setup script'}?`,
      description: 'Servers that already joined stay. New servers using the script are refused.',
      confirmLabel: 'Revoke',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/cluster/join-tokens/${encodeURIComponent(t.id)}`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: ['setup-tokens'] })
        toast.success('Setup script revoked')
      },
    })
  const cols: Column<SetupToken>[] = [
    {
      key: 'name',
      header: 'Setup script',
      primary: true,
      render: (t) => (
        <div>
          <div style={{ fontWeight: 550 }}>{t.name || 'Unnamed'}</div>
          <div className="muted" style={{ fontSize: 12 }}>
            Created {relativeTime(t.createdAt).toLowerCase()}
            {t.requireApproval ? ' · approval required' : ''}
          </div>
        </div>
      ),
    },
    {
      key: 'uses',
      header: 'Servers',
      render: (t) => (
        <span title={t.nodes?.join(', ')}>
          {t.uses} {t.maxUses === -1 ? '· no limit' : `of ${t.maxUses || 1}`}
          {t.nodes?.length ? <span className="muted"> · {t.nodes.join(', ')}</span> : null}
        </span>
      ),
    },
    {
      key: 'state',
      header: 'Status',
      render: (t) =>
        t.revoked ? (
          <Badge>Revoked</Badge>
        ) : t.active ? (
          <Badge tone="success">Valid until {new Date(t.expiresAt).toLocaleDateString()}</Badge>
        ) : (
          <Badge>{new Date(t.expiresAt) < new Date() ? 'Expired' : 'Used up'}</Badge>
        ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (t) =>
        t.active && (
          <Menu
            trigger={(tr) => <Button {...tr} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label="Setup script actions" />}
            items={[{ label: 'Revoke', icon: IconTrash, danger: true, onSelect: () => revoke(t) }]}
          />
        ),
    },
  ]
  return (
    <Panel flush title="Setup scripts" description="Scripts for hosting providers. Each server that uses one joins this cluster automatically." className="mt-24">
      <Table caption="Setup scripts" columns={cols} rows={q.data} rowKey={(t) => t.id} />
      {confirmNode}
    </Panel>
  )
}
