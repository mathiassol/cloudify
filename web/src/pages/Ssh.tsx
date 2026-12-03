import { useState } from 'react'
import { useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  CopyButton,
  CopyField,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  PageHeader,
  Panel,
  Select,
  StatusDot,
  Switch,
  Table,
  Tabs,
  Textarea,
  useConfirm,
  useToast,
  type Column,
} from '../components'
import { IconAdd, IconCheck, IconKeySquare, IconMore, IconShield, IconTrash, IconUserAdd, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { relativeTime } from '../lib/format'
import { useAuthz } from '../lib/session'

// ---------- API shapes ----------

interface Login {
  time: string
  account: string
  from: string
  method: string
  fingerprint?: string
}

interface MyKey {
  id: string
  name: string
  type: string
  fingerprint: string
  comment?: string
  source?: string
  createdAt: string
  installed: number
  lastLogin?: Login
  lastNode?: string
}

interface MyKeys {
  keys: MyKey[]
  serverLogin: boolean
  account: string
  servers: number
}

interface ServerInfo {
  node: string
  name: string
  online: boolean
  supported: boolean
  scannedAt: string
  sshd: { installed: boolean; port?: string; passwordLogin: boolean; rootLogin?: string; managedByUs?: boolean }
  failed24h: number
  failedIps24h: number
  problems?: string[]
}

interface ServerKey {
  fingerprint: string
  type: string
  comment?: string
  managed: boolean
  restricted?: boolean
  ownerId?: string
  owner?: string
  keyName?: string
  places: { node: string; nodeName: string; account: string; managed: boolean }[]
  accounts: string[]
  lastLogin?: Login
  lastNode?: string
}

interface LoginRow extends Login {
  node: string
  nodeName: string
  owner?: string
  keyName?: string
}

interface ServersView {
  servers: ServerInfo[]
  keys: ServerKey[]
  logins: LoginRow[]
  policy: { disablePasswordLogin: boolean; updatedAt?: string }
  serverLogin: { id: string; username: string; keys: number; owner?: boolean }[]
  account: string
  removals: { id: string; node: string; fingerprint: string; state: string; message?: string }[]
}

interface Gateway {
  fingerprint?: string
  sessions: { id: string; pod: string; kind: string; username?: string; from?: string; node: string; startedAt: string }[]
}

type TabKey = 'keys' | 'servers' | 'pods'

export function Ssh() {
  const authz = useAuthz()
  const canServers = authz.canAny('nodes.manage')
  const [params, setParams] = useSearchParams()
  const raw = params.get('tab')
  const tab: TabKey = raw === 'servers' && canServers ? 'servers' : raw === 'pods' ? 'pods' : 'keys'
  return (
    <>
      <PageHeader title="SSH" description="Your SSH keys, who can log in to your servers, and live sessions into pods." />
      <Tabs<TabKey>
        label="SSH sections"
        value={tab}
        onChange={(k) => setParams(k === 'keys' ? {} : { tab: k }, { replace: true })}
        items={[
          { key: 'keys', label: 'Your keys' },
          { key: 'servers', label: 'Server access', hidden: !canServers },
          { key: 'pods', label: 'Pod SSH' },
        ]}
      />
      <div className="tab-panel" role="tabpanel">
        {tab === 'keys' && <KeysTab />}
        {tab === 'servers' && <ServersTab />}
        {tab === 'pods' && <PodsTab />}
      </div>
    </>
  )
}

const shortFP = (fp: string) => (fp.length > 24 ? `${fp.slice(0, 18)}…${fp.slice(-6)}` : fp)
const keyType = (t: string) => t.replace(/^ssh-/, '').replace('ecdsa-sha2-', 'ecdsa ').replace('sk-', 'security key ')

// ---------- Your keys ----------

function KeysTab() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [adding, setAdding] = useState<'paste' | 'github' | null>(null)
  const q = useQuery({ queryKey: ['ssh', 'keys'], queryFn: () => api<MyKeys>('/ssh/keys') })
  const d = q.data

  const remove = (k: MyKey) =>
    confirm({
      title: `Remove ${k.name}?`,
      description: d?.serverLogin
        ? 'It is removed from every server within a few seconds. Sessions already open stay open.'
        : 'The key is removed from your account.',
      confirmLabel: 'Remove key',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/ssh/keys/${encodeURIComponent(k.id)}`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: ['ssh'] })
        toast.success('Key removed', k.name)
      },
    })

  const columns: Column<MyKey>[] = [
    {
      key: 'name',
      header: 'Key',
      primary: true,
      render: (k) => (
        <div style={{ minWidth: 0 }}>
          <div className="truncate" style={{ fontWeight: 550 }}>
            {k.name}
          </div>
          <div className="row" style={{ ['--gap' as string]: '4px', flexWrap: 'nowrap' }}>
            <span className="mono muted truncate" style={{ fontSize: 12 }} title={k.fingerprint}>
              {shortFP(k.fingerprint)}
            </span>
            <CopyButton value={k.fingerprint} label="Copy fingerprint" />
          </div>
        </div>
      ),
    },
    { key: 'type', header: 'Type', render: (k) => <Badge mono>{keyType(k.type)}</Badge> },
    {
      key: 'servers',
      header: 'On servers',
      render: (k) =>
        d?.serverLogin ? (
          k.installed >= (d?.servers ?? 0) && k.installed > 0 ? (
            <Badge tone="success">
              <IconCheck size={12} /> All {k.installed}
            </Badge>
          ) : (
            <Badge tone="accent">
              {k.installed} of {d?.servers ?? 0}
            </Badge>
          )
        ) : (
          <span className="muted">Not installed</span>
        ),
    },
    {
      key: 'used',
      header: 'Last login',
      hideOnMobile: true,
      render: (k) =>
        k.lastLogin ? (
          <span title={`${k.lastLogin.account}@${k.lastNode} from ${k.lastLogin.from}`}>
            {relativeTime(k.lastLogin.time)}
            <span className="muted"> · {k.lastLogin.from}</span>
          </span>
        ) : (
          <span className="muted">Never</span>
        ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (k) => (
        <Menu
          trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${k.name}`} />}
          items={[{ label: 'Remove key', icon: IconTrash, danger: true, onSelect: () => remove(k) }]}
        />
      ),
    },
  ]

  return (
    <div className="stack" style={{ ['--gap' as string]: '20px' }}>
      {d &&
        (d.serverLogin ? (
          <Callout tone="neutral" icon={IconShield} title={`Your keys can log in as ${d.account} on ${d.servers === 1 ? 'your server' : `all ${d.servers} servers`}`}>
            Cloudify installs them on every server, including servers added later, and removes them if your Server login permission is
            revoked. Use them with <code>ssh {d.account}@&lt;server&gt;</code>.
          </Callout>
        ) : (
          <Callout tone="neutral" icon={IconShield} title="Your keys are not installed on servers">
            You don’t have the Server login permission, so these keys stay in your account. Pods never need keys: use{' '}
            <code>cloudify ssh &lt;pod&gt;</code>.
          </Callout>
        ))}
      <Panel
        flush
        title="Your SSH keys"
        description="Public keys only. Your private key never leaves your computer."
        actions={
          <>
            <Button size="sm" variant="ghost" onClick={() => setAdding('github')}>
              Import from GitHub
            </Button>
            <Button size="sm" icon={IconAdd} onClick={() => setAdding('paste')}>
              Add key
            </Button>
          </>
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load your keys" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Your SSH keys"
            columns={columns}
            rows={d?.keys}
            loading={q.isPending}
            rowKey={(k) => k.id}
            empty={
              <EmptyState
                compact
                icon={IconKeySquare}
                title="No SSH keys yet"
                description="Add the public key of each computer you log in from, or import the keys on your GitHub account."
                actions={
                  <Button icon={IconAdd} onClick={() => setAdding('paste')}>
                    Add key
                  </Button>
                }
              />
            }
          />
        )}
      </Panel>
      {adding === 'paste' && <AddKeyDialog onClose={() => setAdding(null)} />}
      {adding === 'github' && <GitHubDialog onClose={() => setAdding(null)} />}
      {confirmNode}
    </div>
  )
}

function AddKeyDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState('')
  const [key, setKey] = useState('')
  const add = useMutation({
    mutationFn: () => api('/ssh/keys', { method: 'POST', body: { name: name.trim(), publicKey: key } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['ssh'] })
      toast.success('Key added')
      onClose()
    },
  })
  return (
    <Dialog
      open
      onClose={() => !add.isPending && onClose()}
      title="Add SSH key"
      description="Paste the public key (.pub file) of the computer you log in from."
      wide
      onSubmit={() => key.trim() && add.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={add.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={add.isPending} disabled={!key.trim()}>
            Add key
          </Button>
        </>
      }
    >
      <div className="stack">
        {add.isError && (
          <Callout tone="danger" icon={IconWarning} title="Could not add the key">
            {errorMessage(add.error)}
          </Callout>
        )}
        <Field label="Public key">
          <Textarea
            className="mono"
            rows={4}
            spellCheck={false}
            value={key}
            onChange={(e) => setKey(e.target.value)}
            placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA… you@laptop"
          />
        </Field>
        <Field label="Name" optional hint="Defaults to the key's comment, e.g. you@laptop.">
          <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Laptop" />
        </Field>
        <div className="muted" style={{ fontSize: 13 }}>
          Show your key: <code>cat ~/.ssh/id_ed25519.pub</code> (macOS/Linux) or{' '}
          <code>type $env:USERPROFILE\.ssh\id_ed25519.pub</code> (Windows). No key yet? Create one with <code>ssh-keygen -t ed25519</code>.
        </div>
      </div>
    </Dialog>
  )
}

function GitHubDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [user, setUser] = useState('')
  const imp = useMutation({
    mutationFn: () => api<{ added: unknown[]; skipped: number }>('/ssh/keys/github', { method: 'POST', body: { username: user.trim() } }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: ['ssh'] })
      toast.success(
        r.added.length ? `Imported ${r.added.length} key${r.added.length === 1 ? '' : 's'}` : 'No new keys',
        r.skipped ? `${r.skipped} already added` : undefined,
      )
      onClose()
    },
  })
  return (
    <Dialog
      open
      onClose={() => !imp.isPending && onClose()}
      title="Import keys from GitHub"
      description="Adds the public SSH keys listed on your GitHub profile (github.com/<you>.keys)."
      onSubmit={() => user.trim() && imp.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={imp.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={imp.isPending} disabled={!user.trim()}>
            Import
          </Button>
        </>
      }
    >
      <div className="stack">
        {imp.isError && (
          <Callout tone="danger" icon={IconWarning} title="Import failed">
            {errorMessage(imp.error)}
          </Callout>
        )}
        <Field label="GitHub username">
          <Input autoComplete="off" spellCheck={false} value={user} onChange={(e) => setUser(e.target.value)} placeholder="octocat" />
        </Field>
      </div>
    </Dialog>
  )
}

// ---------- Server access ----------

function ServersTab() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [adopting, setAdopting] = useState<ServerKey | null>(null)
  const q = useQuery({ queryKey: ['ssh', 'servers'], queryFn: () => api<ServersView>('/ssh/servers'), refetchInterval: 15000 })
  const d = q.data
  const refresh = () => qc.invalidateQueries({ queryKey: ['ssh'] })

  const policy = useMutation({
    mutationFn: (disable: boolean) => api('/ssh/policy', { method: 'PUT', body: { disablePasswordLogin: disable } }),
    onSuccess: (_, disable) => {
      refresh()
      toast.success(disable ? 'Password login is being turned off' : 'Password login setting removed', 'Servers apply it within a few seconds.')
    },
    onError: (e) => toast.error(e, 'Could not change the setting'),
  })

  const removeKey = (k: ServerKey) =>
    confirm({
      title: `Remove this key from ${k.places.length === 1 ? k.places[0].nodeName : `${new Set(k.places.map((p) => p.node)).size} servers`}?`,
      description: (
        <>
          <span className="mono">{k.comment || shortFP(k.fingerprint)}</span> can no longer log in as {k.accounts.join(', ')}.
          {k.lastLogin && (
            <>
              {' '}
              It was last used {relativeTime(k.lastLogin.time).toLowerCase()} from {k.lastLogin.from}.
            </>
          )}
        </>
      ),
      confirmLabel: 'Remove key',
      variant: 'danger',
      onConfirm: async () => {
        await api('/ssh/servers/remove', { method: 'POST', body: { fingerprint: k.fingerprint } })
        refresh()
        toast.success('Removing the key', 'Servers apply it within a few seconds.')
      },
    })

  if (q.isError) return <EmptyState icon={IconWarning} title="Could not load server access" description={errorMessage(q.error)} />
  if (!d) return <Panel padded>Loading…</Panel>

  const unknown = d.keys.filter((k) => !k.owner).length
  const pwOn = d.servers.filter((s) => s.sshd.installed && s.sshd.passwordLogin)
  const noKeys = d.serverLogin.filter((p) => p.keys === 0)

  const keyCols: Column<ServerKey>[] = [
    {
      key: 'key',
      header: 'Key',
      primary: true,
      render: (k) => (
        <div style={{ minWidth: 0 }}>
          <div className="truncate" style={{ fontWeight: 550 }}>
            {k.keyName || k.comment || keyType(k.type)}
          </div>
          <div className="row" style={{ ['--gap' as string]: '4px', flexWrap: 'nowrap' }}>
            <span className="mono muted truncate" style={{ fontSize: 12 }} title={k.fingerprint}>
              {shortFP(k.fingerprint)}
            </span>
            <CopyButton value={k.fingerprint} label="Copy fingerprint" />
          </div>
        </div>
      ),
    },
    {
      key: 'owner',
      header: 'Belongs to',
      render: (k) =>
        k.owner ? (
          <span className="row" style={{ ['--gap' as string]: '6px' }}>
            <span>{k.owner}</span>
            {k.managed && <Badge tone="success">Managed</Badge>}
          </span>
        ) : (
          <Badge tone="warning">Unknown</Badge>
        ),
    },
    {
      key: 'where',
      header: 'Can log in as',
      render: (k) => (
        <span className="mono" style={{ fontSize: 12.5 }}>
          {Array.from(new Set(k.places.map((p) => `${p.account}@${p.nodeName}`))).join(', ')}
          {k.restricted && <span className="muted"> (restricted)</span>}
        </span>
      ),
    },
    {
      key: 'last',
      header: 'Last login',
      hideOnMobile: true,
      render: (k) =>
        k.lastLogin ? (
          <span title={`${k.lastLogin.account}@${k.lastNode}`}>
            {relativeTime(k.lastLogin.time)}
            <span className="muted"> · {k.lastLogin.from}</span>
          </span>
        ) : (
          <span className="muted">Not in the last 30 days</span>
        ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (k) =>
        k.managed ? (
          <span className="muted" style={{ fontSize: 12 }}>
            Via {k.owner}’s keys
          </span>
        ) : (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label="Key actions" />}
            items={[
              { label: k.owner ? 'Let Cloudify manage it' : 'Assign to a user…', icon: IconUserAdd, onSelect: () => setAdopting(k) },
              { label: 'Remove from servers', icon: IconTrash, danger: true, onSelect: () => removeKey(k) },
            ]}
          />
        ),
    },
  ]

  const loginCols: Column<LoginRow>[] = [
    { key: 'time', header: 'When', render: (l) => <span title={new Date(l.time).toLocaleString()}>{relativeTime(l.time)}</span> },
    {
      key: 'who',
      header: 'Login',
      primary: true,
      render: (l) => (
        <span className="mono" style={{ fontSize: 12.5 }}>
          {l.account}@{l.nodeName}
        </span>
      ),
    },
    {
      key: 'how',
      header: 'With',
      render: (l) =>
        l.method === 'publickey' ? (
          <span>{l.owner ? `${l.owner} · ${l.keyName}` : <span className="mono muted">{shortFP(l.fingerprint ?? 'key')}</span>}</span>
        ) : (
          <Badge tone="warning">{l.method === 'password' ? 'Password' : l.method}</Badge>
        ),
    },
    { key: 'from', header: 'From', render: (l) => <span className="mono">{l.from}</span> },
  ]

  return (
    <div className="stack" style={{ ['--gap' as string]: '20px' }}>
      {(unknown > 0 || noKeys.length > 0) && (
        <Callout tone="warning" icon={IconWarning} title="Worth a look">
          <ul className="dns-conflicts">
            {unknown > 0 && (
              <li>
                {unknown} key{unknown === 1 ? '' : 's'} on your servers {unknown === 1 ? 'is' : 'are'} not linked to anyone in Cloudify. Assign{' '}
                {unknown === 1 ? 'it' : 'them'} to a user, or remove {unknown === 1 ? 'it' : 'them'} if you don’t recognise{' '}
                {unknown === 1 ? 'it' : 'them'}.
              </li>
            )}
            {noKeys.map((p) => (
              <li key={p.id}>
                {p.username} has Server login but no SSH keys yet.
              </li>
            ))}
          </ul>
        </Callout>
      )}

      <div className="ssh-servers">
        {d.servers.map((s) => (
          <Panel padded key={s.node} className="ssh-server">
            <div className="row row--between">
              <span style={{ fontWeight: 600 }}>{s.name}</span>
              <StatusDot tone={s.online ? 'success' : 'danger'} label={s.online ? 'Online' : 'Offline'} />
            </div>
            {!s.supported ? (
              <div className="muted">Not available on this operating system.</div>
            ) : !s.sshd.installed ? (
              <div className="muted">No SSH server installed.</div>
            ) : (
              <dl className="ssh-facts">
                <dt>SSH port</dt>
                <dd className="mono">{s.sshd.port || '22'}</dd>
                <dt>Password login</dt>
                <dd>{s.sshd.passwordLogin ? <Badge tone="warning">On</Badge> : <Badge tone="success">Off</Badge>}</dd>
                <dt>Root login</dt>
                <dd>{rootLogin(s.sshd.rootLogin)}</dd>
                <dt>Failed logins (24 h)</dt>
                <dd>
                  {s.failed24h > 0 ? (
                    <span>
                      {s.failed24h.toLocaleString()} <span className="muted">from {s.failedIps24h.toLocaleString()} addresses</span>
                    </span>
                  ) : (
                    'None'
                  )}
                </dd>
              </dl>
            )}
            {s.problems?.map((p) => (
              <div key={p} className="field__error">
                {p}
              </div>
            ))}
            <div className="muted" style={{ fontSize: 12 }}>
              Checked {relativeTime(s.scannedAt).toLowerCase()}
            </div>
          </Panel>
        ))}
      </div>

      <Panel padded>
        <Switch
          checked={d.policy.disablePasswordLogin}
          disabled={policy.isPending}
          onChange={(v) => policy.mutate(v)}
          label="Turn off password login on all servers"
          description={
            pwOn.length && !d.policy.disablePasswordLogin
              ? `Password login is on for ${pwOn.map((s) => s.name).join(', ')}. Bots constantly guess passwords; with it off, only SSH keys can log in. Cloudify checks that every server has a key first, so you can’t lock yourself out.`
              : 'Only SSH keys can log in. Cloudify adds a small sshd setting on every server (also on servers added later) and removes it when you turn this off.'
          }
        />
      </Panel>

      <Panel
        flush
        title="Keys on your servers"
        description={`Every key in authorized_keys on every server. People with the Server login permission (${
          d.serverLogin.map((p) => p.username).join(', ') || 'nobody'
        }) get their keys installed as ${d.account} automatically.`}
      >
        <Table
          caption="Keys on your servers"
          columns={keyCols}
          rows={d.keys}
          rowKey={(k) => k.fingerprint}
          empty={<EmptyState compact icon={IconKeySquare} title="No keys on any server" description="Add your key under Your keys." />}
        />
      </Panel>

      <Panel flush title="Recent logins" description="Successful SSH logins to your servers in the last 30 days, from the servers' own logs.">
        <Table
          caption="Recent logins"
          columns={loginCols}
          rows={d.logins}
          rowKey={(l) => `${l.node}${l.time}${l.from}`}
          empty={<EmptyState compact icon={IconShield} title="No logins recorded" description="Nobody logged in over SSH in the last 30 days." />}
        />
      </Panel>

      {adopting && <AdoptDialog k={adopting} onClose={() => setAdopting(null)} />}
      {confirmNode}
    </div>
  )
}

function rootLogin(v?: string) {
  switch (v) {
    case 'yes':
      return <Badge tone="warning">With password</Badge>
    case 'prohibit-password':
    case 'without-password':
      return 'Keys only'
    case 'no':
      return 'Off'
    case 'forced-commands-only':
      return 'Commands only'
    default:
      return v || '—'
  }
}

function AdoptDialog({ k, onClose }: { k: ServerKey; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const users = useQuery({
    queryKey: ['users'],
    queryFn: () => api<{ users: { id: string; username: string; disabled?: boolean }[] }>('/users').then((r) => r.users),
  })
  const [userId, setUserId] = useState(k.ownerId ?? '')
  const [name, setName] = useState(k.comment ?? '')
  const adopt = useMutation({
    mutationFn: () => api('/ssh/servers/adopt', { method: 'POST', body: { fingerprint: k.fingerprint, userId, name: name.trim() } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['ssh'] })
      toast.success('Key assigned')
      onClose()
    },
  })
  return (
    <Dialog
      open
      onClose={() => !adopt.isPending && onClose()}
      title="Assign key to a user"
      description="The key becomes one of their keys. While they have Server login it stays on every server; when they lose it, the key is removed everywhere."
      onSubmit={() => userId && adopt.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={adopt.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={adopt.isPending} disabled={!userId}>
            Assign
          </Button>
        </>
      }
    >
      <div className="stack">
        {adopt.isError && (
          <Callout tone="danger" icon={IconWarning} title="Could not assign the key">
            {errorMessage(adopt.error)}
          </Callout>
        )}
        <div className="mono muted" style={{ fontSize: 12.5 }}>
          {k.fingerprint}
        </div>
        <Field label="User">
          <Select value={userId} onChange={(e) => setUserId(e.target.value)}>
            <option value="">Choose a user…</option>
            {(users.data ?? [])
              .filter((u) => !u.disabled)
              .map((u) => (
                <option key={u.id} value={u.id}>
                  {u.username}
                </option>
              ))}
          </Select>
        </Field>
        <Field label="Name" optional>
          <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Laptop" />
        </Field>
      </div>
    </Dialog>
  )
}

// ---------- Pod SSH ----------

function PodsTab() {
  const q = useQuery({ queryKey: ['ssh', 'gateway'], queryFn: () => api<Gateway>('/ssh/gateway'), refetchInterval: 10000 })
  const cols: Column<Gateway['sessions'][number]>[] = [
    { key: 'pod', header: 'Pod', primary: true, render: (s) => <span className="mono">{s.pod}</span> },
    { key: 'who', header: 'User', render: (s) => s.username || '—' },
    { key: 'kind', header: 'Via', render: (s) => <Badge>{s.kind === 'ssh' ? 'SSH' : 'Web terminal'}</Badge> },
    { key: 'from', header: 'From', hideOnMobile: true, render: (s) => <span className="mono">{s.from || '—'}</span> },
    { key: 'since', header: 'Started', render: (s) => relativeTime(s.startedAt) },
  ]
  return (
    <div className="stack" style={{ ['--gap' as string]: '20px' }}>
      <Panel title="Connect to a pod" description="No keys or open ports needed: the CLI signs you in with your Cloudify account and checks your permissions.">
        <div className="stack" style={{ ['--gap' as string]: '14px' }}>
          <div>
            <div className="steps__title">Open a shell</div>
            <CopyField value="cloudify ssh <pod>" />
          </div>
          <div>
            <div className="steps__title">Use ssh, scp, sftp, VS Code or JetBrains</div>
            <CopyField value="cloudify ssh-config >> ~/.ssh/config" />
            <div className="muted" style={{ fontSize: 13, marginTop: 6 }}>
              Adds a host per pod named after it (a pod called mypod becomes <code>cfy-mypod</code>). Connect like to any SSH host, e.g.{' '}
              <code>scp file.txt cfy-mypod:/data/</code>, or pick it in VS Code’s Remote-SSH.
            </div>
          </div>
          {q.data?.fingerprint && (
            <div>
              <div className="steps__title">Host key fingerprint</div>
              <CopyField value={q.data.fingerprint} />
              <div className="muted" style={{ fontSize: 13, marginTop: 6 }}>
                If ssh ever asks you to confirm the host key, it should show this fingerprint. It is the same on every server.
              </div>
            </div>
          )}
        </div>
      </Panel>
      <Panel flush title="Live sessions" description="SSH and web-terminal sessions into pods right now.">
        <Table
          caption="Live sessions"
          columns={cols}
          rows={q.data?.sessions}
          loading={q.isPending}
          rowKey={(s) => s.id}
          empty={<EmptyState compact icon={IconShield} title="No open sessions" description="Nobody is connected to a pod right now." />}
        />
      </Panel>
    </div>
  )
}
