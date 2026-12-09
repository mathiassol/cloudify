import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Checkbox,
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
} from '../components'
import { IconAdd, IconDownload, IconEdit, IconLayer, IconMore, IconPlay, IconRestart, IconSave, IconStop, IconTrash, IconWarning } from '../icons'
import { API_BASE, api, ApiError, errorMessage } from '../lib/api'
import { useAuthz } from '../lib/session'
import { pk, type Project, type Stack } from '../lib/projects'
import type { Pod } from '../lib/workloads'
import { PhaseBadge } from '../features/pods/bits'
import { ProjectPeoplePanel } from '../features/ProjectPeoplePanel'

export function ProjectDetail() {
  const { id = '' } = useParams()
  const [params, setParams] = useSearchParams()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const authz = useAuthz()
  const [confirm, confirmNode] = useConfirm()
  const [addingEnv, setAddingEnv] = useState(false)
  const q = useQuery({ queryKey: pk.one(id), queryFn: () => api<{ project: Project }>(`/projects/${encodeURIComponent(id)}`), refetchInterval: 5000 })
  const p = q.data?.project
  const env = params.get('env') && p?.environments.includes(params.get('env')!) ? params.get('env')! : (p?.environments[0] ?? 'production')
  const stack = useQuery({
    queryKey: pk.stack(`${id}.${env}`),
    queryFn: () => api<{ stack: Stack }>(`/stacks/${encodeURIComponent(`${id}.${env}`)}`, { quiet: true }),
    retry: (n, e) => !(e instanceof ApiError && e.status === 404) && n < 2,
    refetchInterval: 4000,
  })
  const canManage = authz.can('pods.manage', `project:${id}/${env}`)
  const refresh = () => qc.invalidateQueries({ queryKey: pk.one(id) })

  const act = useMutation({
    mutationFn: (a: 'start' | 'stop' | 'restart') =>
      api<{ pods: number }>(`/projects/${encodeURIComponent(id)}/${a}?environment=${encodeURIComponent(env)}`, { method: 'POST' }),
    onSuccess: (r, a) => {
      refresh()
      toast.success(`${a === 'start' ? 'Starting' : a === 'stop' ? 'Stopping' : 'Restarting'} ${r.pods} pod${r.pods === 1 ? '' : 's'}`)
    },
    onError: (e) => toast.error(e, 'Could not do that'),
  })

  if (q.isError) {
    return (
      <>
        <PageHeader title="Project" back={{ to: '/projects', label: 'Projects' }} />
        <Panel>
          <EmptyState icon={IconWarning} title="Could not load the project" description={errorMessage(q.error)} />
        </Panel>
      </>
    )
  }
  if (!p) return <PageHeader title={id} back={{ to: '/projects', label: 'Projects' }} />

  const pods = p.pods.filter((x) => (x.environment ?? 'production') === env)
  const removeEnv = () =>
    confirm({
      title: `Remove environment ${env}?`,
      description: pods.length ? `Its ${pods.length} pods and their data are deleted too.` : 'It has no pods.',
      confirmLabel: 'Remove environment',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/projects/${encodeURIComponent(id)}/environments/${encodeURIComponent(env)}?pods=delete`, { method: 'DELETE' })
        setParams({})
        refresh()
      },
    })
  const removeProject = () =>
    confirm({
      title: `Delete project ${p.name}?`,
      description: p.pods.length ? `All ${p.pods.length} pods in every environment and their data are deleted.` : 'It has no pods.',
      confirmLabel: 'Delete project',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/projects/${encodeURIComponent(id)}?pods=delete`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: pk.all })
        navigate('/projects')
      },
    })

  const st = stack.data?.stack
  const podCols: Column<Pod>[] = [
    {
      key: 'name',
      header: 'Pod',
      primary: true,
      render: (x) => (
        <div style={{ minWidth: 0 }}>
          <Link to={`/pods/${encodeURIComponent(x.name)}`} style={{ fontWeight: 550 }}>
            {x.name}
          </Link>
          <div className="muted mono truncate" style={{ fontSize: 12 }}>
            {x.image}
          </div>
        </div>
      ),
    },
    {
      key: 'names',
      header: 'Reached as',
      render: (x) => (
        <span className="mono" style={{ fontSize: 12.5 }}>
          {(x.aliases?.length ? x.aliases : [x.name]).join(', ')}
        </span>
      ),
    },
    {
      key: 'status',
      header: 'Status',
      render: (x) => {
        const waiting = st?.pods.find((s) => s.pod === x.name && s.waiting)
        return waiting ? <Badge tone="accent">Waiting for {waiting.waiting}</Badge> : <PhaseBadge pod={x} />
      },
    },
    { key: 'node', header: 'Server', hideOnMobile: true, render: (x) => <span className="muted">{x.nodeName ?? x.node}</span> },
  ]

  return (
    <>
      <PageHeader
        title={p.name}
        description={
          st?.app?.startsWith('repo:')
            ? `Deployed from Git (${st.app.slice(5)}). ${p.description ?? ''}`.trim()
            : st?.app
              ? `Deployed from the app catalog (${st.app.replace(/^builtin\//, '')}). ${p.description ?? ''}`.trim()
              : p.description || `Pods in an environment reach each other by name, for example db or db.${p.id}.internal.`
        }
        back={{ to: '/projects', label: 'Projects' }}
        actions={
          canManage && (
            <div className="row" style={{ ['--gap' as string]: '6px' }}>
              <Button icon={IconLayer} onClick={() => navigate(`/deploy?compose=1&project=${encodeURIComponent(id)}&env=${encodeURIComponent(env)}`)}>
                {st ? 'Update compose file' : 'Deploy a compose file'}
              </Button>
              <Menu
                trigger={(t) => <Button {...t} variant="ghost" iconOnly icon={IconMore} aria-label="Project actions" />}
                items={[
                  { label: 'Add environment…', icon: IconAdd, onSelect: () => setAddingEnv(true) },
                  { label: 'Download project file', icon: IconDownload, onSelect: () => window.open(`${API_BASE}/config/projects/${encodeURIComponent(p.id)}`, '_self') },
                  ...(p.environments.length > 1 ? [{ label: `Remove ${env}…`, icon: IconTrash, danger: true, onSelect: removeEnv }] : []),
                  { label: 'Delete project…', icon: IconTrash, danger: true, onSelect: removeProject },
                ]}
              />
            </div>
          )
        }
      />
      <div className="stack" style={{ ['--gap' as string]: '24px' }}>
        {p.environments.length > 1 && (
          <Segmented label="Environment" value={env} onChange={(e) => setParams({ env: e })} options={p.environments.map((e) => ({ key: e, label: e }))} />
        )}
        {st && st.state !== 'running' && (
          <Callout
            tone={st.state === 'failed' ? 'danger' : 'accent'}
            icon={st.state === 'failed' ? IconWarning : IconPlay}
            title={st.state === 'failed' ? 'Some services could not start' : 'Starting services in order'}
          >
            {st.message || 'Each service starts once the services it depends on are up.'}
          </Callout>
        )}
        <Panel
          flush
          title={`${env} pods`}
          actions={
            canManage &&
            pods.length > 0 && (
              <div className="row" style={{ ['--gap' as string]: '4px' }}>
                <Button size="sm" variant="ghost" icon={IconPlay} onClick={() => act.mutate('start')}>
                  Start all
                </Button>
                <Button size="sm" variant="ghost" icon={IconRestart} onClick={() => act.mutate('restart')}>
                  Restart all
                </Button>
                <Button size="sm" variant="ghost" icon={IconStop} onClick={() => act.mutate('stop')}>
                  Stop all
                </Button>
              </div>
            )
          }
        >
          <Table
            caption="Pods"
            columns={podCols}
            rows={pods}
            rowKey={(x) => x.name}
            empty={
              <EmptyState
                compact
                icon={IconLayer}
                title="No pods in this environment"
                description={`Deploy a compose file here, or create a pod and choose project ${p.id}.`}
              />
            }
          />
        </Panel>
        {st?.endpoints && st.endpoints.length > 0 && (
          <Panel title="Published ports" description="The compose file publishes these. Give them a public address in the pod's Endpoints tab.">
            <ul className="plain-list" style={{ fontSize: 13.5 }}>
              {st.endpoints.map((e) => (
                <li key={`${e.pod}-${e.port}`}>
                  <Link to={`/pods/${encodeURIComponent(e.pod)}?tab=endpoints`}>{e.service}</Link> port {e.port} ({e.kind})
                </li>
              ))}
            </ul>
          </Panel>
        )}
        {st?.warnings && st.warnings.length > 0 && (
          <Panel title="From the compose file" description="What Cloudify does differently from Docker Compose for this stack.">
            <ul className="plain-list" style={{ fontSize: 13.5 }}>
              {st.warnings.map((w, i) => (
                <li key={i}>{w}</li>
              ))}
            </ul>
          </Panel>
        )}
        <VariablesPanel key={`${env}-${JSON.stringify(p.variables ?? {})}`} project={p} env={env} canManage={canManage} />
        <ProjectPeoplePanel project={p.id} />
      </div>
      {addingEnv && (
        <AddEnvironmentDialog project={p} onClose={() => setAddingEnv(false)} onAdded={(e) => (setAddingEnv(false), setParams({ env: e }), refresh())} />
      )}
      {confirmNode}
    </>
  )
}

function VariablesPanel({ project, env, canManage }: { project: Project; env: string; canManage: boolean }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [scope, setScope] = useState<'*' | 'env'>('*')
  const key = scope === '*' ? '*' : env
  const initial = Object.entries(project.variables?.[key] ?? {}).map(([k, v]) => ({ k, v }))
  const [rows, setRows] = useState(initial)
  useEffect(() => setRows(Object.entries(project.variables?.[key] ?? {}).map(([k, v]) => ({ k, v }))), [key, project.variables])
  const dirty = JSON.stringify(rows) !== JSON.stringify(initial)
  const save = useMutation({
    mutationFn: () => {
      const vars = { ...(project.variables ?? {}) }
      vars[key] = Object.fromEntries(rows.filter((r) => r.k.trim()).map((r) => [r.k.trim(), r.v]))
      return api<{ restarted: number }>(`/projects/${encodeURIComponent(project.id)}`, { method: 'PATCH', body: { variables: vars } })
    },
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: pk.one(project.id) })
      toast.success('Variables saved', r.restarted ? `${r.restarted} pod${r.restarted === 1 ? '' : 's'} restart to pick them up.` : undefined)
    },
    onError: (e) => toast.error(e, 'Could not save'),
  })
  return (
    <Panel
      title="Shared variables"
      description="Environment variables every pod in the project gets. A pod's own variables win."
      actions={
        <Segmented
          label="Scope"
          value={scope}
          onChange={setScope}
          options={[
            { key: '*', label: 'All environments' },
            { key: 'env', label: `Only ${env}` },
          ]}
        />
      }
      footer={
        canManage && (
          <Button variant="primary" icon={IconSave} disabled={!dirty} loading={save.isPending} onClick={() => save.mutate()}>
            Save variables
          </Button>
        )
      }
    >
      <div className="stack" style={{ ['--gap' as string]: '8px' }}>
        {rows.map((r, i) => (
          <div key={i} className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
            <Input
              mono
              value={r.k}
              placeholder="NAME"
              disabled={!canManage}
              onChange={(e) => setRows(rows.map((x, j) => (j === i ? { ...x, k: e.target.value } : x)))}
              style={{ maxWidth: 260 }}
            />
            <Input
              mono
              value={r.v}
              placeholder="value"
              disabled={!canManage}
              onChange={(e) => setRows(rows.map((x, j) => (j === i ? { ...x, v: e.target.value } : x)))}
            />
            {canManage && (
              <Button variant="ghost" iconOnly icon={IconTrash} aria-label="Remove variable" onClick={() => setRows(rows.filter((_, j) => j !== i))} />
            )}
          </div>
        ))}
        {rows.length === 0 && (
          <div className="muted" style={{ fontSize: 13 }}>
            None yet.
          </div>
        )}
        {canManage && (
          <div>
            <Button size="sm" icon={IconAdd} onClick={() => setRows([...rows, { k: '', v: '' }])}>
              Add variable
            </Button>
          </div>
        )}
      </div>
    </Panel>
  )
}

function AddEnvironmentDialog({ project, onClose, onAdded }: { project: Project; onClose: () => void; onAdded: (env: string) => void }) {
  const [name, setName] = useState('staging')
  const [from, setFrom] = useState(project.environments[0] ?? '')
  const [data, setData] = useState(false)
  const add = useMutation({
    mutationFn: () =>
      api(`/projects/${encodeURIComponent(project.id)}/environments`, { method: 'POST', body: { name: name.trim(), from, data: !!from && data } }),
    onSuccess: () => onAdded(name.trim()),
  })
  const valid = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name.trim()) && !project.environments.includes(name.trim())
  return (
    <Dialog
      open
      onClose={() => !add.isPending && onClose()}
      title="Add environment"
      description="A separate private network with its own pods, for example to try changes before production."
      onSubmit={() => valid && add.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={add.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" icon={IconEdit} disabled={!valid} loading={add.isPending}>
            Add environment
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
        <Field label="Name">
          <Input mono value={name} onChange={(e) => setName(e.target.value.toLowerCase())} />
        </Field>
        <Field label="Copy pods from" hint="Same images and settings. Shared variables are copied too.">
          <Select value={from} onChange={(e) => setFrom(e.target.value)}>
            <option value="">Nothing (start empty)</option>
            {project.environments.map((e) => (
              <option key={e} value={e}>
                {e}
              </option>
            ))}
          </Select>
        </Field>
        {from && (
          <Checkbox
            checked={data}
            onChange={setData}
            label="Copy the data too"
            description={`Each copy gets a snapshot of its original’s volumes and runs on the same server. ${from} keeps running; each pod is paused for a moment while its data is read.`}
          />
        )}
      </div>
    </Dialog>
  )
}
