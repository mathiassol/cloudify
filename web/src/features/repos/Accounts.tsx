import { useEffect, useRef, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Dialog, Disclosure, EmptyState, Field, Input, PageHeader, Panel, Select, useConfirm, useToast } from '../../components'
import { IconAdd, IconCheck, IconExternal, IconLink, IconSearch, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { rk, type GitAccount, type GitProvider, type RemoteRepo } from '../../lib/repos'

interface AccountList {
  accounts: GitAccount[]
  blocker?: string
  publicConsole: boolean
}

export function useGitAccounts(enabled: boolean) {
  return useQuery({ queryKey: rk.accounts, queryFn: () => api<AccountList>('/git-accounts'), enabled })
}

/** Git page → connected accounts, with Connect GitHub and token accounts. */
export function AccountsPanel({ list }: { list?: AccountList }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [params, setParams] = useSearchParams()
  const [confirm, confirmNode] = useConfirm()
  const [github, setGithub] = useState(params.get('connect') === 'github')
  const [token, setToken] = useState(false)
  const remove = (a: GitAccount) =>
    confirm({
      title: `Remove ${a.name}?`,
      description:
        a.provider === 'github'
          ? 'Cloudify stops using the GitHub App. Delete the app on GitHub afterwards.'
          : 'Cloudify forgets the token. Repositories added from it must be disconnected first.',
      confirmLabel: 'Remove',
      variant: 'danger',
      onConfirm: async () => {
        const r = await api<{ note?: string }>(`/git-accounts/${encodeURIComponent(a.id)}`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: rk.accounts })
        if (r.note) toast.success(r.note)
      },
    })
  const accounts = list?.accounts ?? []
  return (
    <Panel
      title="Accounts"
      description="Connect a Git host once, then pick repositories from a list. Webhooks and logins are set up for you."
      actions={
        <div className="row" style={{ ['--gap' as string]: '6px' }}>
          <Button size="sm" icon={IconLink} disabled={!!list?.blocker} onClick={() => setGithub(true)}>
            Connect GitHub
          </Button>
          <Button size="sm" variant="ghost" icon={IconAdd} disabled={!!list?.blocker} onClick={() => setToken(true)}>
            Add GitLab, Gitea or Forgejo account
          </Button>
        </div>
      }
    >
      <div className="stack" style={{ ['--gap' as string]: '10px' }}>
        {list?.blocker && (
          <Callout tone="warning" icon={IconWarning}>
            Accounts cannot be connected yet: {list.blocker}.
          </Callout>
        )}
        {accounts.length === 0 ? (
          <p className="muted" style={{ margin: 0, fontSize: 13 }}>
            No accounts yet. Repositories can still be connected by their address.
          </p>
        ) : (
          accounts.map((a) => (
            <div key={a.id} className="row" style={{ ['--gap' as string]: '10px', alignItems: 'flex-start', flexWrap: 'nowrap' }}>
              <div className="grow" style={{ minWidth: 0 }}>
                <div className="row" style={{ ['--gap' as string]: '6px' }}>
                  <span style={{ fontWeight: 550 }}>{a.name}</span>
                  <span className="muted mono" style={{ fontSize: 12 }}>
                    {a.url.replace(/^https?:\/\//, '')}
                  </span>
                  <Badge tone="neutral">{a.repos === 1 ? '1 repository' : `${a.repos} repositories`}</Badge>
                  {!a.hooks && <Badge tone="warning">No webhooks</Badge>}
                </div>
                {a.hookNote && (
                  <div className="muted" style={{ fontSize: 12.5 }}>
                    {a.hookNote}
                  </div>
                )}
                {a.provider === 'github' && (a.installations?.length ?? 0) === 0 && (
                  <div className="muted" style={{ fontSize: 12.5 }}>
                    The app is not installed on any repository yet.
                  </div>
                )}
              </div>
              {a.installUrl && (
                <a className="btn btn--ghost btn--sm" href={a.installUrl} target="_blank" rel="noreferrer">
                  Choose repositories
                </a>
              )}
              <Button size="sm" variant="ghost" icon={IconTrash} iconOnly aria-label={`Remove ${a.name}`} title="Remove" onClick={() => remove(a)} />
            </div>
          ))
        )}
      </div>
      {github && (
        <ConnectGitHubDialog
          publicConsole={!!list?.publicConsole}
          defaultOrg={params.get('org') ?? ''}
          defaultUrl={params.get('github') ?? ''}
          onClose={() => {
            setGithub(false)
            if (params.has('connect')) setParams({}, { replace: true })
          }}
        />
      )}
      {token && <AddTokenAccountDialog publicConsole={!!list?.publicConsole} onClose={() => setToken(false)} />}
      {confirmNode}
    </Panel>
  )
}

/** Creates Cloudify's GitHub App with GitHub's manifest flow. */
function ConnectGitHubDialog({ publicConsole, defaultOrg, defaultUrl, onClose }: { publicConsole: boolean; defaultOrg: string; defaultUrl: string; onClose: () => void }) {
  const [org, setOrg] = useState(defaultOrg)
  const [url, setUrl] = useState(defaultUrl)
  const form = useRef<HTMLFormElement>(null)
  const [post, setPost] = useState<{ action: string; manifest: string } | null>(null)
  const start = useMutation({
    mutationFn: () =>
      api<{ action: string; manifest: string }>('/git-accounts/github', {
        method: 'POST',
        body: { org: org.trim(), url: url.trim(), origin: window.location.origin },
      }),
    onSuccess: (r) => setPost(r),
  })
  // GitHub takes the manifest as a form POST in the browser.
  useEffect(() => {
    if (post) form.current?.submit()
  }, [post])
  return (
    <Dialog
      open
      onClose={() => !start.isPending && onClose()}
      title="Connect GitHub"
      description="Cloudify creates its own GitHub App in your account. GitHub asks you to confirm it, then where to install it."
      onSubmit={() => start.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={start.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" icon={IconExternal} loading={start.isPending || !!post}>
            Continue on GitHub
          </Button>
        </>
      }
    >
      <div className="stack">
        {start.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(start.error)}
          </Callout>
        )}
        {!publicConsole && (
          <Callout tone="warning" icon={IconWarning} title="Pushes need a public console address">
            This console has no public address, so GitHub cannot deliver pushes and pull requests. You can still pick repositories and deploy them by hand. Set a
            public address under Settings first if pushes should deploy.
          </Callout>
        )}
        <Field label="Organization" optional hint="Create the app in this organization instead of your personal account (you must be an owner).">
          <Input mono value={org} onChange={(e) => setOrg(e.target.value)} placeholder="acme" />
        </Field>
        <Disclosure summary="GitHub Enterprise Server" defaultOpen={!!defaultUrl}>
          <Field label="Address" optional hint="Leave empty for github.com.">
            <Input mono value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://github.example.com" />
          </Field>
        </Disclosure>
        <p className="muted" style={{ margin: 0, fontSize: 13 }}>
          The app may read code and metadata, set commit statuses and comment on pull requests. Only you can install it.
        </p>
      </div>
      {post && (
        <form ref={form} method="post" action={post.action} style={{ display: 'none' }}>
          <input type="hidden" name="manifest" value={post.manifest} />
        </form>
      )}
    </Dialog>
  )
}

const PROVIDERS: { key: Exclude<GitProvider, 'github'>; label: string; scopes: string; placeholder: string }[] = [
  { key: 'gitlab', label: 'GitLab', scopes: 'A personal access token with the api scope.', placeholder: 'https://gitlab.com' },
  { key: 'forgejo', label: 'Forgejo', scopes: 'An access token with write:repository, write:issue and read:user (read:organization to list organization repositories).', placeholder: 'https://codeberg.org' },
  { key: 'gitea', label: 'Gitea', scopes: 'An access token with write:repository, write:issue and read:user (read:organization to list organization repositories).', placeholder: 'https://gitea.example.com' },
]

function AddTokenAccountDialog({ publicConsole, onClose }: { publicConsole: boolean; onClose: () => void }) {
  const qc = useQueryClient()
  const [provider, setProvider] = useState<Exclude<GitProvider, 'github'>>('gitlab')
  const [url, setUrl] = useState('')
  const [token, setToken] = useState('')
  const [hookBase, setHookBase] = useState('')
  const p = PROVIDERS.find((x) => x.key === provider)!
  const add = useMutation({
    mutationFn: () =>
      api<{ account: GitAccount }>('/git-accounts', { method: 'POST', body: { provider, url: url.trim(), token: token.trim(), hookBase: hookBase.trim() } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: rk.accounts })
      onClose()
    },
  })
  const valid = token.trim() !== '' && (provider === 'gitlab' || url.trim() !== '')
  return (
    <Dialog
      open
      onClose={() => !add.isPending && onClose()}
      title="Add a GitLab, Gitea or Forgejo account"
      description="Cloudify lists the repositories the token reaches, adds their webhooks and clones with it. The token is stored encrypted."
      onSubmit={() => valid && add.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={add.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={!valid} loading={add.isPending}>
            Add account
          </Button>
        </>
      }
    >
      <div className="stack">
        {add.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(add.error)}
          </Callout>
        )}
        <div className="form-grid">
          <Field label="Host">
            <Select value={provider} onChange={(e) => setProvider(e.target.value as Exclude<GitProvider, 'github'>)}>
              {PROVIDERS.map((x) => (
                <option key={x.key} value={x.key}>
                  {x.label}
                </option>
              ))}
            </Select>
          </Field>
          <Field
            label="Address"
            optional={provider === 'gitlab'}
            hint={
              /^http:\/\//i.test(url.trim())
                ? 'Plain http:// works only for a server on your own network, and the token then travels unencrypted. Prefer https://.'
                : provider === 'gitlab'
                  ? 'Default: gitlab.com.'
                  : undefined
            }
          >
            <Input mono value={url} onChange={(e) => setUrl(e.target.value)} placeholder={p.placeholder} />
          </Field>
        </div>
        <Field label="Access token" hint={p.scopes}>
          <Input mono type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" />
        </Field>
        <Disclosure summary="Webhook address" defaultOpen={!publicConsole}>
          <Field
            label="Cloudify's address for the Git host"
            optional
            hint={
              publicConsole
                ? 'Default: the console’s public address.'
                : 'The console has no public address. Give the address your Git host reaches Cloudify at (for a host on your network, e.g. http://192.168.1.10:7080), or pushes will not deploy by themselves.'
            }
          >
            <Input mono value={hookBase} onChange={(e) => setHookBase(e.target.value)} placeholder="https://cloudify.example.com" />
          </Field>
        </Disclosure>
      </div>
    </Dialog>
  )
}

/** Picks a repository from an account's list. */
export function RepoPicker({
  accounts,
  account,
  onAccount,
  value,
  onPick,
}: {
  accounts: GitAccount[]
  account: string
  onAccount: (id: string) => void
  value?: RemoteRepo
  onPick: (r: RemoteRepo) => void
}) {
  const [q, setQ] = useState('')
  const repos = useQuery({
    queryKey: rk.accountRepos(account),
    queryFn: () => api<{ repos: RemoteRepo[] }>(`/git-accounts/${encodeURIComponent(account)}/repos`).then((r) => r.repos),
    enabled: account !== '',
    staleTime: 60_000,
  })
  const shown = (repos.data ?? []).filter((r) => r.fullName.toLowerCase().includes(q.trim().toLowerCase())).slice(0, 100)
  const acc = accounts.find((a) => a.id === account)
  return (
    <div className="stack" style={{ ['--gap' as string]: '10px' }}>
      <div className="form-grid">
        <Field label="Account">
          <Select value={account} onChange={(e) => onAccount(e.target.value)}>
            {accounts.map((a) => (
              <option key={a.id} value={a.id}>
                {a.name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Search">
          <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="owner/name" />
        </Field>
      </div>
      {repos.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(repos.error)}
        </Callout>
      ) : repos.isPending ? (
        <p className="muted" style={{ margin: 0, fontSize: 13 }}>
          Loading repositories…
        </p>
      ) : shown.length === 0 ? (
        <EmptyState
          compact
          icon={IconSearch}
          title="No repositories"
          description={acc?.provider === 'github' ? 'Install the GitHub App on more repositories, then look again.' : 'The token reaches no repository with that name.'}
        />
      ) : (
        <div role="listbox" aria-label="Repositories" className="panel" style={{ maxHeight: 240, overflow: 'auto' }}>
          {shown.map((r) => {
            const on = value?.fullName === r.fullName
            return (
              <button
                key={r.fullName}
                type="button"
                role="option"
                aria-selected={on}
                className="row"
                onClick={() => onPick(r)}
                style={{
                  ['--gap' as string]: '8px',
                  width: '100%',
                  padding: '8px 12px',
                  border: 0,
                  background: on ? 'var(--accent-soft)' : 'transparent',
                  color: 'inherit',
                  textAlign: 'left',
                  cursor: 'pointer',
                  flexWrap: 'nowrap',
                }}
              >
                <span className="mono grow truncate" style={{ fontSize: 13 }}>
                  {r.fullName}
                </span>
                {r.private && <Badge tone="neutral">Private</Badge>}
                {on && <IconCheck size={16} />}
              </button>
            )
          })}
        </div>
      )}
      {acc?.installUrl && (
        <a href={acc.installUrl} target="_blank" rel="noreferrer" className="muted" style={{ fontSize: 12.5 }}>
          Missing a repository? Add it to the GitHub App's installation.
        </a>
      )}
    </div>
  )
}

/** GitHub sends the browser back here: after creating the app (created) and after installing it (installed). */
export function GitHubReturn() {
  const { step = '', account = '' } = useParams()
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const ran = useRef(false)
  const finish = useMutation({
    mutationFn: () =>
      step === 'created'
        ? api<{ account: GitAccount }>(`/git-accounts/${encodeURIComponent(account)}/github/finish`, {
            method: 'POST',
            body: { code: params.get('code') ?? '', state: params.get('state') ?? '' },
          })
        : api<{ account: GitAccount }>(`/git-accounts/${encodeURIComponent(account)}/sync`, { method: 'POST' }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: rk.accounts })
      if (step === 'installed') {
        toast.success(`${r.account.name} is connected`)
        navigate('/repos', { replace: true })
      }
    },
  })
  useEffect(() => {
    if (ran.current) return
    ran.current = true
    finish.mutate()
  }, [finish])
  const acc = finish.data?.account
  return (
    <>
      <PageHeader title="Connect GitHub" back={{ to: '/repos', label: 'Git' }} />
      <Panel>
        {finish.isError ? (
          <EmptyState icon={IconWarning} title="GitHub is not connected" description={errorMessage(finish.error)} />
        ) : step === 'created' && acc ? (
          <EmptyState
            icon={IconCheck}
            title={`The app ${acc.name} is ready`}
            description="Now install it on the repositories Cloudify may deploy. GitHub brings you back here."
            actions={
              acc.installUrl && (
                <a className="btn btn--primary" href={acc.installUrl}>
                  Install on GitHub
                </a>
              )
            }
          />
        ) : (
          <EmptyState icon={IconLink} title="Finishing…" description="Talking to GitHub." />
        )}
      </Panel>
    </>
  )
}
