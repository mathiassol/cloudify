import { useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Checkbox, CopyButton, Dialog, EmptyState, Field, Input, PageHeader, Panel, Segmented, Select, Table, type Column } from '../components'
import { IconAdd, IconCode, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { relativeTime } from '../lib/format'
import { useNodes } from '../lib/pods'
import { useAuthz } from '../lib/session'
import { AccountsPanel, RepoPicker, useGitAccounts } from '../features/repos/Accounts'
import {
  KIND_LABEL,
  nameFromURL,
  rk,
  shortCommit,
  STATE_LABEL,
  STATE_TONE,
  type Deploy,
  type GitAccount,
  type RemoteRepo,
  type Repo,
  type RepoAuth,
  type RepoKind,
} from '../lib/repos'

/** Git: apps deployed from repositories. */
export function Repos() {
  const authz = useAuthz()
  const navigate = useNavigate()
  const [adding, setAdding] = useState(false)
  const q = useQuery({ queryKey: rk.all, queryFn: () => api<{ repos: Repo[] }>('/repos'), refetchInterval: 5000 })
  const canCreate = authz.can('pods.create')
  const accounts = useGitAccounts(canCreate)
  const cols: Column<Repo>[] = [
    {
      key: 'name',
      header: 'App',
      primary: true,
      render: (r) => (
        <div style={{ minWidth: 0 }}>
          <Link to={`/repos/${encodeURIComponent(r.id)}`} style={{ fontWeight: 550 }}>
            {r.id}
          </Link>
          <div className="muted mono truncate" style={{ fontSize: 12 }}>
            {r.remote ?? r.url.replace(/^https?:\/\//, '')}
            {r.branch ? ` @ ${r.branch}` : ''}
          </div>
        </div>
      ),
    },
    { key: 'kind', header: 'Build', hideOnMobile: true, render: (r) => <span className="muted">{KIND_LABEL[r.kind]}</span> },
    {
      key: 'last',
      header: 'Last deploy',
      render: (r) =>
        r.last ? (
          <span className="row" style={{ ['--gap' as string]: '6px', display: 'inline-flex' }}>
            <Badge tone={STATE_TONE[r.last.state]}>{STATE_LABEL[r.last.state]}</Badge>
            <span className="muted">
              {relativeTime(r.last.at)}
              {r.last.commit ? ` · ${shortCommit(r.last.commit)}` : ''}
            </span>
          </span>
        ) : (
          <span className="muted">Never</span>
        ),
    },
  ]
  return (
    <>
      <PageHeader
        title="Git"
        description="Apps built from your repositories: from a Dockerfile, a compose file, or detected automatically. Each runs as a project."
        actions={
          canCreate && (
            <Button variant="primary" icon={IconAdd} onClick={() => setAdding(true)}>
              Connect repository
            </Button>
          )
        }
      />
      <div className="stack" style={{ ['--gap' as string]: '24px' }}>
        <Panel flush>
          {q.isError ? (
            <EmptyState compact icon={IconWarning} title="Could not load repositories" description={errorMessage(q.error)} />
          ) : (
            <Table
              caption="Repositories"
              columns={cols}
              rows={q.data?.repos}
              loading={q.isPending}
              rowKey={(r) => r.id}
              onRowClick={(r) => navigate(`/repos/${encodeURIComponent(r.id)}`)}
              empty={
                <EmptyState
                  icon={IconCode}
                  title="No repositories yet"
                  description="Connect a GitHub, GitLab, Gitea or Forgejo repository (or any Git server). Cloudify builds it and keeps the last builds for rollbacks."
                  actions={
                    canCreate && (
                      <Button variant="primary" icon={IconAdd} onClick={() => setAdding(true)}>
                        Connect repository
                      </Button>
                    )
                  }
                />
              }
            />
          )}
        </Panel>
        {canCreate && <AccountsPanel list={accounts.data} />}
      </div>
      {adding && <ConnectDialog accounts={accounts.data?.accounts ?? []} onClose={() => setAdding(false)} />}
    </>
  )
}

function ConnectDialog({ accounts, onClose }: { accounts: GitAccount[]; onClose: () => void }) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const authz = useAuthz()
  const nodes = useNodes(authz.can('nodes.view'))
  const [source, setSource] = useState<'account' | 'url'>(accounts.length > 0 ? 'account' : 'url')
  const [account, setAccount] = useState(accounts[0]?.id ?? '')
  const [picked, setPicked] = useState<RemoteRepo | undefined>()
  const [autoDeploy, setAutoDeploy] = useState(true)
  const [url, setUrl] = useState('')
  const [name, setName] = useState('')
  const [touched, setTouched] = useState(false)
  const [branch, setBranch] = useState('')
  const [auth, setAuth] = useState<RepoAuth>('none')
  const [user, setUser] = useState('')
  const [token, setToken] = useState('')
  const [kind, setKind] = useState<RepoKind>('auto')
  const [path, setPath] = useState('')
  const [context, setContext] = useState('')
  const [port, setPort] = useState('')
  const [health, setHealth] = useState('')
  const [env, setEnv] = useState('')
  const [node, setNode] = useState('')
  const [created, setCreated] = useState<Repo | null>(null)
  const fromAccount = source === 'account' && accounts.length > 0
  const id = touched ? name : fromAccount ? nameFromURL(picked?.fullName ?? '') : nameFromURL(url)
  const ssh = !fromAccount && /^(git@|ssh:\/\/)/.test(url.trim())
  const authUsed: RepoAuth = fromAccount ? 'account' : ssh ? 'ssh' : auth === 'ssh' ? 'none' : auth
  const create = useMutation({
    mutationFn: () => {
      const envMap: Record<string, string> = {}
      for (const line of env.split('\n')) {
        const i = line.indexOf('=')
        if (i > 0) envMap[line.slice(0, i).trim()] = line.slice(i + 1)
      }
      const common = {
        id,
        branch: branch.trim(),
        kind,
        path: path.trim(),
        context: context.trim(),
        port: Number(port) || 0,
        healthPath: health.trim(),
        env: envMap,
        node,
      }
      return api<{ repo: Repo; deploy?: Deploy; hookNote?: string }>('/repos', {
        method: 'POST',
        body: fromAccount
          ? { ...common, auth: 'account', account, remote: picked?.fullName ?? '', autoDeploy }
          : { ...common, url: url.trim(), auth: authUsed, username: user.trim(), secret: authUsed === 'token' ? token : '' },
      })
    },
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: rk.all })
      qc.invalidateQueries({ queryKey: rk.accounts })
      if (r.repo.publicKey) setCreated(r.repo)
      else navigate(`/repos/${encodeURIComponent(r.repo.id)}`)
    },
  })
  const valid =
    /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(id) &&
    (fromAccount ? !!picked : url.trim() !== '' && (authUsed !== 'token' || token !== ''))

  if (created) {
    return (
      <Dialog
        open
        onClose={onClose}
        title="Add the deploy key"
        description="Add this key to the repository as a deploy key (read access is enough), then deploy."
        footer={
          <Button variant="primary" onClick={() => navigate(`/repos/${encodeURIComponent(created.id)}`)}>
            I added it
          </Button>
        }
      >
        <div className="stack">
          <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap', alignItems: 'flex-start' }}>
            <code className="mono" style={{ fontSize: 12, wordBreak: 'break-all', flex: 1 }}>
              {created.publicKey}
            </code>
            <CopyButton value={created.publicKey ?? ''} />
          </div>
          <p className="muted" style={{ margin: 0, fontSize: 13 }}>
            GitHub: repository → Settings → Deploy keys. GitLab: Settings → Repository → Deploy keys. Gitea and Forgejo: Settings → Deploy keys.
          </p>
        </div>
      </Dialog>
    )
  }
  return (
    <Dialog
      open
      wide
      onClose={() => !create.isPending && onClose()}
      title="Connect a repository"
      description="Cloudify clones the branch, builds it on a server and runs it. Images stay in your cluster."
      onSubmit={() => valid && create.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={!valid} loading={create.isPending}>
            {ssh ? 'Connect' : 'Connect and deploy'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {create.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(create.error)}
          </Callout>
        )}
        {accounts.length > 0 && (
          <Segmented
            label="Where the repository comes from"
            value={source}
            onChange={setSource}
            options={[
              { key: 'account', label: 'From an account' },
              { key: 'url', label: 'By address' },
            ]}
          />
        )}
        {fromAccount ? (
          <>
            <RepoPicker
              accounts={accounts}
              account={account}
              onAccount={(a) => {
                setAccount(a)
                setPicked(undefined)
              }}
              value={picked}
              onPick={setPicked}
            />
            <Checkbox
              checked={autoDeploy}
              onChange={setAutoDeploy}
              label="Deploy on every push"
              description="The account adds the webhook to the repository. Nothing to copy."
            />
          </>
        ) : (
          <Field label="Repository" hint="https:// address, or git@host:owner/repo.git for a private repository with a deploy key.">
            <Input mono value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://github.com/owner/app" autoFocus />
          </Field>
        )}
        <div className="form-grid">
          <Field label="Name" hint="Becomes the project name.">
            <Input
              mono
              value={id}
              onChange={(e) => {
                setTouched(true)
                setName(e.target.value.toLowerCase())
              }}
            />
          </Field>
          <Field label="Branch" optional hint="Default: the repository's default branch.">
            <Input mono value={branch} onChange={(e) => setBranch(e.target.value)} placeholder={picked?.defaultBranch ?? 'main'} />
          </Field>
        </div>
        {!ssh && !fromAccount && (
          <div className="form-grid">
            <Field label="Access">
              <Select value={auth === 'ssh' ? 'none' : auth} onChange={(e) => setAuth(e.target.value as RepoAuth)}>
                <option value="none">Public repository</option>
                <option value="token">Private: access token</option>
              </Select>
            </Field>
            {auth === 'token' && (
              <Field label="Token" hint="A read-only token. GitLab: username oauth2 or the token's name.">
                <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
                  <Input mono value={user} onChange={(e) => setUser(e.target.value)} placeholder="username" style={{ maxWidth: 130 }} />
                  <Input mono type="password" value={token} onChange={(e) => setToken(e.target.value)} placeholder="token" autoComplete="off" />
                </div>
              </Field>
            )}
          </div>
        )}
        <div className="form-grid">
          <Field label="Build">
            <Select value={kind} onChange={(e) => setKind(e.target.value as RepoKind)}>
              <option value="auto">Detect (Dockerfile, compose file, or language)</option>
              <option value="dockerfile">Dockerfile</option>
              <option value="compose">Compose file</option>
              <option value="railpack">No Dockerfile: detect the language</option>
            </Select>
          </Field>
          <Field label="Folder" optional hint="Build from a folder of a monorepo.">
            <Input mono value={context} onChange={(e) => setContext(e.target.value)} placeholder="apps/web" />
          </Field>
          {(kind === 'dockerfile' || kind === 'compose') && (
            <Field label={kind === 'compose' ? 'Compose file' : 'Dockerfile'} optional>
              <Input mono value={path} onChange={(e) => setPath(e.target.value)} placeholder={kind === 'compose' ? 'compose.yaml' : 'Dockerfile'} />
            </Field>
          )}
        </div>
        {kind !== 'compose' && (
          <div className="form-grid">
            <Field label="Port" optional hint="The port the app listens on.">
              <Input type="number" value={port} onChange={(e) => setPort(e.target.value)} placeholder="3000" className="input--narrow" />
            </Field>
            <Field label="Health check path" optional hint="Default: the port accepts connections.">
              <Input mono value={health} onChange={(e) => setHealth(e.target.value)} placeholder="/health" />
            </Field>
          </div>
        )}
        <Field label="Environment variables" optional hint="KEY=VALUE per line. For a compose file they fill its ${VARIABLES}.">
          <textarea
            className="input input--mono"
            rows={3}
            value={env}
            onChange={(e) => setEnv(e.target.value)}
            spellCheck={false}
            placeholder="NODE_ENV=production"
          />
        </Field>
        {nodes.data && nodes.data.length > 1 && (
          <Field label="Server" optional hint="Builds and first runs there. Images are copied to every server.">
            <Select value={node} onChange={(e) => setNode(e.target.value)} className="input--narrow">
              <option value="">This server</option>
              {nodes.data.map((n) => (
                <option key={n.id} value={n.id} disabled={!n.online}>
                  {n.name}
                </option>
              ))}
            </Select>
          </Field>
        )}
      </div>
    </Dialog>
  )
}
