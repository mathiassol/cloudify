import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, CopyButton, EmptyState, PageHeader, Panel, SkeletonText, Table, useConfirm, useToast, type Column } from '../components'
import { IconPlay, IconTrash, IconWarning } from '../icons'
import { api, API_BASE, ApiError, errorMessage } from '../lib/api'
import { formatDateTime, relativeTime } from '../lib/format'
import { useAuthz } from '../lib/session'
import { RepoSettings } from '../features/repos/RepoSettings'
import { IDLE, KIND_LABEL, rk, shortCommit, STATE_LABEL, STATE_TONE, type Deploy, type Repo } from '../lib/repos'

export function RepoDetail() {
  const { id = '' } = useParams()
  const authz = useAuthz()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [selected, setSelected] = useState<string | null>(null)
  const repo = useQuery({ queryKey: rk.one(id), queryFn: () => api<{ repo: Repo }>(`/repos/${encodeURIComponent(id)}`).then((r) => r.repo) })
  const deploys = useQuery({
    queryKey: rk.deploys(id),
    queryFn: () => api<{ deploys: Deploy[] }>(`/repos/${encodeURIComponent(id)}/deploys`).then((r) => r.deploys),
    refetchInterval: (q) => (q.state.data?.some((d) => !IDLE.includes(d.state)) ? 2000 : 15_000),
  })
  const canDeploy = authz.can('pods.create')
  const deploy = useMutation({
    mutationFn: () => api<{ deploy: Deploy }>(`/repos/${encodeURIComponent(id)}/deploy`, { method: 'POST' }),
    onSuccess: (r) => {
      setSelected(r.deploy.id)
      qc.invalidateQueries({ queryKey: rk.deploys(id) })
    },
    onError: (e) => toast.error(e, 'Could not start a deploy'),
  })
  const rollback = (d: Deploy) =>
    confirm({
      title: `Roll back to ${shortCommit(d.commit)}?`,
      description: 'Its build runs again (nothing is rebuilt). Apps without volumes switch over without downtime.',
      confirmLabel: 'Roll back',
      onConfirm: async () => {
        const r = await api<{ deploy: Deploy }>(`/repos/${encodeURIComponent(id)}/deploys/${encodeURIComponent(d.id)}/rollback`, { method: 'POST' })
        setSelected(r.deploy.id)
        qc.invalidateQueries({ queryKey: rk.deploys(id) })
      },
    })
  const approve = (d: Deploy) =>
    confirm({
      title: `Build pull request #${d.pr} from ${d.fork}?`,
      description: `Commit ${shortCommit(d.commit)} comes from a fork. Its code runs with this app's settings and environment variables, so look at it first. A newer push needs a new approval.`,
      confirmLabel: 'Approve and build',
      onConfirm: async () => {
        await api(`/repos/${encodeURIComponent(id)}/deploys/${encodeURIComponent(d.id)}/approve`, { method: 'POST' })
        setSelected(d.id)
        qc.invalidateQueries({ queryKey: rk.deploys(id) })
      },
    })
  const remove = () =>
    confirm({
      title: `Disconnect ${id}?`,
      description: 'Choose whether its pods and their data go too.',
      confirmLabel: 'Disconnect and delete pods',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/repos/${encodeURIComponent(id)}?pods=delete`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: rk.all })
        navigate('/repos')
      },
    })

  if (repo.isError) {
    const nf = repo.error instanceof ApiError && repo.error.status === 404
    return (
      <>
        <PageHeader title={id} back={{ to: '/repos', label: 'Git' }} />
        <Panel>
          <EmptyState icon={IconWarning} title={nf ? 'Repository not found' : 'Could not load it'} description={nf ? undefined : errorMessage(repo.error)} />
        </Panel>
      </>
    )
  }
  const r = repo.data
  const list = deploys.data ?? []
  const shown = selected ?? list[0]?.id ?? null
  const cols: Column<Deploy>[] = [
    {
      key: 'commit',
      header: 'Commit',
      primary: true,
      render: (d) => (
        <div style={{ minWidth: 0 }}>
          <div className="truncate" style={{ fontWeight: d.id === shown ? 600 : 500 }}>
            {d.message || (d.state === 'queued' ? 'Waiting to start' : '—')}
          </div>
          <div className="muted mono" style={{ fontSize: 12 }}>
            {shortCommit(d.commit) || '········'} {d.branch ? `· ${d.branch}` : ''} {d.author ? `· ${d.author}` : ''}
          </div>
        </div>
      ),
    },
    {
      key: 'state',
      header: 'State',
      render: (d) => (
        <span title={d.error}>
          <Badge tone={STATE_TONE[d.state]}>{STATE_LABEL[d.state]}</Badge>
        </span>
      ),
    },
    { key: 'when', header: 'Started', hideOnMobile: true, render: (d) => <span className="muted">{relativeTime(d.createdAt)}</span> },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (d) =>
        canDeploy && d.state === 'awaiting-approval' ? (
          <Button
            size="sm"
            variant="primary"
            onClick={(e) => {
              e.stopPropagation()
              approve(d)
            }}
          >
            Approve
          </Button>
        ) : canDeploy && d.state === 'superseded' && !d.environment?.startsWith('pr-') ? (
          <Button
            size="sm"
            variant="ghost"
            onClick={(e) => {
              e.stopPropagation()
              rollback(d)
            }}
          >
            Roll back
          </Button>
        ) : null,
    },
  ]
  return (
    <>
      <PageHeader
        title={id}
        description={r ? `${r.remote ?? r.url}${r.branch ? ` · ${r.branch}` : ''} · ${KIND_LABEL[r.kind]}` : undefined}
        back={{ to: '/repos', label: 'Git' }}
        actions={
          canDeploy && (
            <div className="row" style={{ ['--gap' as string]: '6px' }}>
              <Link to={`/projects/${encodeURIComponent(id)}`} className="btn btn--ghost">
                Project
              </Link>
              <Button variant="ghost" icon={IconTrash} onClick={remove}>
                Disconnect
              </Button>
              <Button variant="primary" icon={IconPlay} loading={deploy.isPending} onClick={() => deploy.mutate()}>
                Deploy now
              </Button>
            </div>
          )
        }
      />
      <div className="stack" style={{ ['--gap' as string]: '24px' }}>
        {r?.publicKey && (
          <Callout tone="accent" icon={IconWarning} title="Deploy key">
            <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap', alignItems: 'flex-start' }}>
              <code className="mono" style={{ fontSize: 12, wordBreak: 'break-all', flex: 1 }}>
                {r.publicKey}
              </code>
              <CopyButton value={r.publicKey} />
            </div>
            <span className="muted" style={{ fontSize: 12.5 }}>
              It must be added to the repository as a deploy key (read access).
            </span>
          </Callout>
        )}
        <div className="detail-grid">
          <Panel flush title="Deploys">
            {deploys.isPending ? (
              <div className="pad-x">
                <SkeletonText lines={3} />
              </div>
            ) : (
              <Table
                caption="Deploys"
                columns={cols}
                rows={list}
                rowKey={(d) => d.id}
                onRowClick={(d) => setSelected(d.id)}
                empty={<EmptyState compact icon={IconPlay} title="No deploys yet" description="Deploy the newest commit to start." />}
              />
            )}
          </Panel>
          {shown && <DeployLog repo={id} deploy={list.find((d) => d.id === shown)} />}
        </div>
        {r && canDeploy && <RepoSettings repo={r} />}
      </div>
      {confirmNode}
    </>
  )
}

/** The build log of one deploy, followed while it runs. */
function DeployLog({ repo, deploy }: { repo: string; deploy?: Deploy }) {
  const [text, setText] = useState('')
  const box = useRef<HTMLPreElement>(null)
  const id = deploy?.id
  const waiting = deploy?.state === 'awaiting-approval'
  useEffect(() => {
    if (!id || waiting) return
    setText('')
    let offset = 0
    let stop = false
    const ac = new AbortController()
    const poll = async () => {
      while (!stop) {
        try {
          const res = await fetch(`${API_BASE}/repos/${encodeURIComponent(repo)}/deploys/${encodeURIComponent(id)}/log?offset=${offset}`, {
            credentials: 'same-origin',
            signal: ac.signal,
          })
          if (!res.ok) break
          const chunk = await res.text()
          offset = Number(res.headers.get('X-Log-Offset') ?? offset)
          if (chunk) {
            setText((t) => t + chunk)
            requestAnimationFrame(() => {
              const el = box.current
              if (el && el.scrollHeight - el.scrollTop - el.clientHeight < 120) el.scrollTop = el.scrollHeight
            })
          }
          if (res.headers.get('X-Done') === 'true') break
        } catch {
          break
        }
        await new Promise((r) => setTimeout(r, 1500))
      }
    }
    void poll()
    return () => {
      stop = true
      ac.abort()
    }
  }, [repo, id, waiting])
  if (!deploy) return null
  if (waiting) {
    return (
      <Panel title={`Pull request #${deploy.pr} · ${shortCommit(deploy.commit)}`} description={`From the fork ${deploy.fork}`}>
        <Callout tone="warning" icon={IconWarning} title="Waiting for approval">
          Pull requests from forks never build by themselves: their code would run with this app's settings. Look at the commit on the Git host, then approve it in
          the list. Each new push needs a new approval.
        </Callout>
      </Panel>
    )
  }
  return (
    <Panel
      title={`Build log · ${shortCommit(deploy.commit) || deploy.id}`}
      description={
        deploy.finishedAt
          ? `${STATE_LABEL[deploy.state]} ${relativeTime(deploy.finishedAt)} (started ${formatDateTime(deploy.createdAt)})`
          : deploy.step || STATE_LABEL[deploy.state]
      }
    >
      {deploy.error && (
        <Callout tone="danger" icon={IconWarning} className="mb-16">
          {deploy.error}
        </Callout>
      )}
      <pre ref={box} className="logs logs--wrap mono" style={{ maxHeight: 520, overflow: 'auto', margin: 0, fontSize: 12 }}>
        {text || 'Waiting for output…'}
      </pre>
    </Panel>
  )
}
