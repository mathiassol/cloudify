import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, CopyField, Dialog, Field, Input, Panel, PasswordInput, Select, SkeletonText, Switch, Table, Textarea, useConfirm, useToast, type Column } from '../components'
import { IconAdd, IconEdit, IconLogin, IconTrash, IconWarning } from '../icons'
import { API_BASE, api, errorMessage } from '../lib/api'
import { useRoles } from '../lib/queries'
import { useSession } from '../lib/session'

interface PublicProvider {
  id: string
  name: string
  kind: string
}

interface Provider {
  id: string
  name: string
  kind: 'oidc' | 'github'
  issuer: string
  clientId: string
  scopes?: string[]
  groupsClaim?: string
  allowedDomains?: string[]
  allowedGroups?: string[]
  autoCreate: boolean
  roleMap?: Record<string, string[]>
  enabled: boolean
  hasSecret: boolean
  callbackUrl: string
}

const PRESETS: { key: string; name: string; kind: 'oidc' | 'github'; issuer: string; hint: string }[] = [
  { key: 'google', name: 'Google', kind: 'oidc', issuer: 'https://accounts.google.com', hint: 'Google Cloud console → APIs & Services → Credentials → OAuth client ID (Web application).' },
  { key: 'github', name: 'GitHub', kind: 'github', issuer: 'https://github.com', hint: 'GitHub → Settings → Developer settings → OAuth Apps → New OAuth App. Groups are your organizations and org/team names.' },
  { key: 'microsoft', name: 'Microsoft', kind: 'oidc', issuer: 'https://login.microsoftonline.com/common/v2.0', hint: 'Microsoft Entra → App registrations → New registration (Web). Use your tenant id instead of "common" to allow only your organization.' },
  { key: 'authentik', name: 'Authentik', kind: 'oidc', issuer: 'https://auth.example.com/application/o/cloudify/', hint: 'Applications → Providers → OAuth2/OpenID. The issuer is shown on the provider page.' },
  { key: 'keycloak', name: 'Keycloak', kind: 'oidc', issuer: 'https://id.example.com/realms/main', hint: 'Realm → Clients → Create client (OpenID Connect, client authentication on). Add a "groups" mapper for group roles.' },
  { key: 'oidc', name: 'Other OpenID Connect', kind: 'oidc', issuer: '', hint: 'Any provider with OpenID Connect discovery (/.well-known/openid-configuration).' },
]

const ssoKey = ['sso', 'providers'] as const

/** "Continue with …" buttons on the sign-in page. */
export function SsoButtons({ next }: { next: string }) {
  const q = useQuery({
    queryKey: ['sso', 'public'],
    queryFn: () => api<{ providers: PublicProvider[] }>('/auth/sso', { quiet: true }).then((r) => r.providers ?? []),
    retry: false,
  })
  if (!q.data?.length) return null
  return (
    <>
      <div className="divider">or</div>
      {q.data.map((p) => (
        <a key={p.id} className="btn btn--block" href={`${API_BASE}/auth/sso/${encodeURIComponent(p.id)}/start?next=${encodeURIComponent(next)}`}>
          <IconLogin size={18} /> Continue with {p.name}
        </a>
      ))}
    </>
  )
}

const lines = (s: string) =>
  s
    .split(/[\n,]+/)
    .map((x) => x.trim())
    .filter(Boolean)

/** Settings → General → Single sign-on. */
export function SsoProvidersPanel() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [editing, setEditing] = useState<Provider | 'new' | null>(null)
  const q = useQuery({ queryKey: ssoKey, queryFn: () => api<{ providers: Provider[]; callbackBase: string }>('/auth/sso/providers') })
  const columns: Column<Provider>[] = [
    {
      key: 'name',
      header: 'Provider',
      primary: true,
      render: (p) => (
        <div style={{ minWidth: 0 }}>
          <strong>{p.name}</strong>
          <div className="muted truncate mono" style={{ fontSize: 12.5 }}>
            {p.issuer}
          </div>
        </div>
      ),
    },
    { key: 'accounts', header: 'New people', render: (p) => (p.autoCreate ? 'Get an account' : <span className="muted">Link first</span>) },
    { key: 'status', header: 'Status', render: (p) => (p.enabled ? <Badge tone="success">On</Badge> : <Badge>Off</Badge>) },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (p) => (
        <div className="row" style={{ ['--gap' as string]: '4px', flexWrap: 'nowrap' }}>
          <Button size="sm" variant="ghost" iconOnly icon={IconEdit} aria-label={`Edit ${p.name}`} onClick={() => setEditing(p)} />
          <Button
            size="sm"
            variant="ghost"
            iconOnly
            icon={IconTrash}
            aria-label={`Remove ${p.name}`}
            onClick={() =>
              confirm({
                title: `Remove ${p.name}?`,
                description: 'People who only sign in this way need another way in (a password or passkey) first.',
                confirmLabel: 'Remove',
                variant: 'danger',
                onConfirm: async () => {
                  await api(`/auth/sso/providers/${encodeURIComponent(p.id)}`, { method: 'DELETE' })
                  qc.invalidateQueries({ queryKey: ['sso'] })
                  toast.success(`${p.name} removed`)
                },
              })
            }
          />
        </div>
      ),
    },
  ]
  return (
    <Panel
      title="Single sign-on"
      description="Let people sign in with Google, GitHub, Microsoft, Authentik, Keycloak or another OpenID Connect provider. Their groups there can give them roles here."
      actions={
        <Button size="sm" icon={IconAdd} onClick={() => setEditing('new')}>
          Add provider
        </Button>
      }
      flush={!!q.data?.providers.length}
    >
      {q.isPending ? (
        <SkeletonText lines={2} />
      ) : q.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(q.error)}
        </Callout>
      ) : q.data.providers.length === 0 ? (
        <p className="muted" style={{ margin: 0, fontSize: 13.5 }}>
          No providers yet. Sign-ins through a provider skip Cloudify's own two-step check, so require it at the provider.
        </p>
      ) : (
        <Table caption="Sign-in providers" columns={columns} rows={q.data.providers} rowKey={(p) => p.id} />
      )}
      {editing && q.data && <ProviderDialog provider={editing === 'new' ? null : editing} callbackBase={q.data.callbackBase} onClose={() => setEditing(null)} />}
      {confirmNode}
    </Panel>
  )
}

function ProviderDialog({ provider, callbackBase, onClose }: { provider: Provider | null; callbackBase: string; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const roles = useRoles()
  const isNew = !provider
  const [preset, setPreset] = useState(isNew ? 'google' : '')
  const pr = PRESETS.find((p) => p.key === preset)
  const [id, setId] = useState(provider?.id ?? 'google')
  const [name, setName] = useState(provider?.name ?? 'Google')
  const [kind, setKind] = useState<'oidc' | 'github'>(provider?.kind ?? 'oidc')
  const [issuer, setIssuer] = useState(provider?.issuer ?? 'https://accounts.google.com')
  const [clientId, setClientId] = useState(provider?.clientId ?? '')
  const [secret, setSecret] = useState('')
  const [scopes, setScopes] = useState((provider?.scopes ?? []).join(', '))
  const [domains, setDomains] = useState((provider?.allowedDomains ?? []).join(', '))
  const [groups, setGroups] = useState((provider?.allowedGroups ?? []).join(', '))
  const roleName = (rid: string) => roles.data?.find((r) => r.id === rid)?.name ?? rid
  const [roleMap, setRoleMap] = useState(
    Object.entries(provider?.roleMap ?? {})
      .map(([g, rs]) => `${g} = ${rs.map(roleName).join(', ')}`)
      .join('\n'),
  )
  const [autoCreate, setAutoCreate] = useState(provider?.autoCreate ?? false)
  const [enabled, setEnabled] = useState(provider?.enabled ?? true)
  const choose = (key: string) => {
    const p = PRESETS.find((x) => x.key === key)!
    setPreset(key)
    setId(key)
    setName(p.name)
    setKind(p.kind)
    setIssuer(p.issuer)
  }
  const parseRoles = () => {
    const out: Record<string, string[]> = {}
    for (const l of roleMap.split('\n')) {
      const i = l.indexOf('=')
      if (i <= 0) continue
      const g = l.slice(0, i).trim()
      out[g] = lines(l.slice(i + 1)).map((n) => roles.data?.find((r) => r.name === n || r.id === n)?.id ?? n)
    }
    return out
  }
  const save = useMutation({
    mutationFn: () =>
      api(`/auth/sso/providers/${encodeURIComponent(id.trim())}`, {
        method: 'PUT',
        body: {
          name,
          kind,
          issuer,
          clientId,
          clientSecret: secret,
          scopes: lines(scopes),
          allowedDomains: lines(domains),
          allowedGroups: lines(groups),
          roleMap: parseRoles(),
          autoCreate,
          enabled,
        },
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['sso'] })
      toast.success(isNew ? `${name} added` : `${name} saved`)
      onClose()
    },
  })
  return (
    <Dialog
      open
      wide
      onClose={() => !save.isPending && onClose()}
      title={isNew ? 'Add a sign-in provider' : `Edit ${provider!.name}`}
      onSubmit={() => save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending}>
            {isNew ? 'Add provider' : 'Save'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {save.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(save.error)}
          </Callout>
        )}
        {isNew && (
          <Field label="Provider">
            <Select value={preset} onChange={(e) => choose(e.target.value)}>
              {PRESETS.map((p) => (
                <option key={p.key} value={p.key}>
                  {p.name}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {pr && <div className="muted" style={{ fontSize: 13, marginTop: -6 }}>{pr.hint}</div>}
        <Field label="Redirect URL to give the provider">
          <CopyField value={`${callbackBase}${id.trim() || '<id>'}/callback`} wrap />
        </Field>
        <div className="form-grid">
          <Field label="Id" hint="In the redirect URL; cannot change later.">
            <Input mono value={id} onChange={(e) => setId(e.target.value.toLowerCase())} disabled={!isNew} />
          </Field>
          <Field label="Button label">
            <Input value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
        </div>
        <Field label={kind === 'github' ? 'GitHub address' : 'Issuer URL'} hint={kind === 'github' ? 'https://github.com, or your GitHub Enterprise server.' : undefined}>
          <Input mono value={issuer} onChange={(e) => setIssuer(e.target.value)} placeholder="https://…" />
        </Field>
        <div className="form-grid">
          <Field label="Client id">
            <Input mono value={clientId} onChange={(e) => setClientId(e.target.value)} autoComplete="off" />
          </Field>
          <Field label="Client secret" hint={provider?.hasSecret ? 'Leave empty to keep the current one.' : undefined}>
            <PasswordInput value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="new-password" />
          </Field>
        </div>
        <Switch
          checked={autoCreate}
          onChange={setAutoCreate}
          label="Make an account for new people"
          description="Otherwise only people who linked the provider on their account page can sign in with it."
        />
        <div className="form-grid">
          <Field label="Only these email domains" optional hint="Comma separated; the address must be verified.">
            <Input mono value={domains} onChange={(e) => setDomains(e.target.value)} placeholder="example.com" />
          </Field>
          <Field label="Only these groups" optional hint={kind === 'github' ? 'Organizations or org/team.' : 'Groups from the provider.'}>
            <Input mono value={groups} onChange={(e) => setGroups(e.target.value)} placeholder={kind === 'github' ? 'my-org' : 'cloudify-users'} />
          </Field>
        </div>
        <Field label="Roles from groups" optional hint="One per line: group = role, role. Use * for everyone who signs in. Updated at every sign-in.">
          <Textarea className="mono" rows={3} value={roleMap} onChange={(e) => setRoleMap(e.target.value)} placeholder={'admins = admin\n* = viewer'} />
        </Field>
        {kind === 'oidc' && (
          <Field label="Extra scopes" optional hint="Some providers send groups only with a scope, often 'groups'.">
            <Input mono value={scopes} onChange={(e) => setScopes(e.target.value)} placeholder="groups" />
          </Field>
        )}
        <Switch checked={enabled} onChange={setEnabled} label="Show on the sign-in page" />
      </div>
    </Dialog>
  )
}

/** Account → Sign-in with: providers linked to this account. */
export function LinkedSignInsPanel() {
  const { me, refresh } = useSession()
  const toast = useToast()
  const q = useQuery({
    queryKey: ['sso', 'public'],
    queryFn: () => api<{ providers: PublicProvider[] }>('/auth/sso', { quiet: true }).then((r) => r.providers ?? []),
    retry: false,
  })
  const unlink = useMutation({
    mutationFn: (id: string) => api(`/auth/sso/links/${encodeURIComponent(id)}`, { method: 'DELETE' }),
    onSuccess: () => {
      refresh()
      toast.success('Unlinked')
    },
    onError: (e) => toast.error(e, 'Could not unlink'),
  })
  const linked = me?.user.sso ?? []
  if (!q.data?.length && linked.length === 0) return null
  return (
    <Panel title="Sign in with" description="Use an account you already have elsewhere to sign in here.">
      <ul className="list">
        {(q.data ?? []).map((p) => (
          <li key={p.id}>
            <div className="list__main">
              <div className="list__title">{p.name}</div>
              <div className="list__meta">{linked.includes(p.id) ? 'Linked' : 'Not linked'}</div>
            </div>
            {linked.includes(p.id) ? (
              <Button size="sm" variant="ghost" onClick={() => unlink.mutate(p.id)} loading={unlink.isPending && unlink.variables === p.id}>
                Unlink
              </Button>
            ) : (
              <a className="btn btn--sm" href={`${API_BASE}/auth/sso/${encodeURIComponent(p.id)}/start?link=1`}>
                Link
              </a>
            )}
          </li>
        ))}
      </ul>
      {me && !me.user.hasPassword && (
        <p className="muted" style={{ fontSize: 13, margin: '10px 0 0' }}>
          This account has no password: it signs in through {linked.length === 1 ? 'its provider' : 'its providers'} only.
        </p>
      )}
    </Panel>
  )
}
