import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Callout, CopyButton, Field, Input, Panel, Switch, useToast } from '../../components'
import { IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { rk, type Repo } from '../../lib/repos'

interface Hook {
  url: string
  secret?: string
  note?: string
  managed?: boolean
}

/** Repository → push to deploy, previews and commit statuses. */
export function RepoSettings({ repo }: { repo: Repo }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [previewHost, setPreviewHost] = useState(repo.previewHost ?? '')
  const [statusToken, setStatusToken] = useState('')
  const hook = useQuery({
    queryKey: ['repos', repo.id, 'hook'],
    queryFn: () => api<{ hook: Hook }>(`/repos/${encodeURIComponent(repo.id)}/hook`).then((r) => r.hook),
    enabled: repo.autoDeploy || repo.previews,
  })
  const save = useMutation({
    mutationFn: (patch: Partial<Repo> & { statusToken?: string }) => {
      // The API takes the whole settings object; send it back with the change.
      const { hasSecret: _h, last: _l, publicKey: _p, createdAt: _c, updatedAt: _u, ...rest } = repo as Repo & Record<string, unknown>
      return api<{ repo: Repo }>(`/repos/${encodeURIComponent(repo.id)}`, { method: 'PATCH', body: { ...rest, ...patch } })
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: rk.one(repo.id) })
      qc.invalidateQueries({ queryKey: ['repos', repo.id, 'hook'] })
      toast.success('Saved')
    },
    onError: (e) => toast.error(e, 'Could not save'),
  })
  return (
    <Panel title="Push to deploy and previews">
      <div className="stack">
        <Switch
          checked={!!repo.autoDeploy}
          disabled={save.isPending}
          onChange={(v) => save.mutate({ autoDeploy: v })}
          label="Deploy on every push"
          description={`Pushes to ${repo.branch || 'the default branch'} build and deploy, without downtime when the app has no volumes.`}
        />
        <Switch
          checked={!!repo.previews}
          disabled={save.isPending}
          onChange={(v) => save.mutate({ previews: v })}
          label="Preview every pull request"
          description={`Each pull request gets its own environment (pr-<number>), removed when it closes.${repo.account ? ' Its address is posted on the pull request.' : ''} Pull requests from forks wait until someone approves them.`}
        />
        {repo.previews && (
          <Field label="Preview address" optional hint="With {n} for the pull request number. Needs a domain set up under DNS.">
            <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
              <Input mono value={previewHost} onChange={(e) => setPreviewHost(e.target.value)} placeholder={`pr-{n}.${repo.id}.example.com`} />
              <Button size="sm" disabled={previewHost === (repo.previewHost ?? '')} onClick={() => save.mutate({ previewHost })}>
                Save
              </Button>
            </div>
          </Field>
        )}
        {(repo.autoDeploy || repo.previews) && hook.data?.managed && (
          <p className="muted" style={{ margin: 0, fontSize: 13 }}>
            The account set up the webhook on the Git host. Nothing to add by hand.
          </p>
        )}
        {(repo.autoDeploy || repo.previews) && hook.data && !hook.data.managed && repo.account && (
          <Callout tone="warning" icon={IconWarning} title="No webhook">
            {hook.data.note ?? 'The Git host cannot reach this cluster, so pushes do not deploy by themselves. Deploy now still works.'}
          </Callout>
        )}
        {(repo.autoDeploy || repo.previews) && hook.data && !hook.data.managed && !repo.account && (
          <Callout tone="accent" title="Add this webhook to the repository">
            <div className="stack" style={{ ['--gap' as string]: '6px', fontSize: 13 }}>
              <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
                <span className="muted" style={{ width: 54 }}>
                  URL
                </span>
                <code className="mono truncate" style={{ flex: 1 }}>
                  {hook.data.url}
                </code>
                <CopyButton value={hook.data.url} />
              </div>
              <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
                <span className="muted" style={{ width: 54 }}>
                  Secret
                </span>
                <code className="mono truncate" style={{ flex: 1 }}>
                  {hook.data.secret}
                </code>
                <CopyButton value={hook.data.secret ?? ''} />
              </div>
              <span className="muted">
                Content type application/json; events: push{repo.previews ? ' and pull requests' : ''}. GitHub: Settings → Webhooks. GitLab: Settings → Webhooks
                (put the secret in "Secret token"). Gitea and Forgejo: Settings → Webhooks.
              </span>
              {hook.data.note && <span className="muted">{hook.data.note}</span>}
            </div>
          </Callout>
        )}
        {hook.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(hook.error)}
          </Callout>
        )}
        {repo.auth !== 'token' && repo.auth !== 'account' && (
          <Field
            label="Token for commit statuses"
            optional
            hint="Cloudify marks each commit pending, success or failure on the Git host. Repositories with a token use it already; with a deploy key, add a token that may set statuses."
          >
            <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
              <Input mono type="password" value={statusToken} onChange={(e) => setStatusToken(e.target.value)} autoComplete="off" placeholder="token" />
              <Button size="sm" disabled={!statusToken} onClick={() => save.mutate({ statusToken })}>
                Save
              </Button>
            </div>
          </Field>
        )}
      </div>
    </Panel>
  )
}
