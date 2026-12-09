import { useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Dialog, EmptyState, Field, Input, PageHeader, Panel, Table, type Column } from '../components'
import { IconAdd, IconLayer, IconUpload, IconWarning } from '../icons'
import { ApplyProjectFileDialog } from '../features/ApplyProjectFile'
import { api, errorMessage } from '../lib/api'
import { useAuthz } from '../lib/session'
import { pk, type Project } from '../lib/projects'

/** Projects: groups of pods with environments and private networks. */
export function Projects() {
  const authz = useAuthz()
  const navigate = useNavigate()
  const [creating, setCreating] = useState(false)
  const [applying, setApplying] = useState(false)
  const q = useQuery({ queryKey: pk.all, queryFn: () => api<{ projects: Project[] }>('/projects'), refetchInterval: 10_000 })
  const canCreate = authz.can('pods.create')

  const cols: Column<Project>[] = [
    {
      key: 'name',
      header: 'Project',
      primary: true,
      render: (p) => (
        <div style={{ minWidth: 0 }}>
          <Link to={`/projects/${encodeURIComponent(p.id)}`} style={{ fontWeight: 550 }}>
            {p.name}
          </Link>
          {p.description && (
            <div className="muted truncate" style={{ fontSize: 12.5 }}>
              {p.description}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'envs',
      header: 'Environments',
      render: (p) => (
        <span className="chips">
          {p.environments.map((e) => (
            <span key={e} className="chip chip--static chip--ui">
              {e}
            </span>
          ))}
        </span>
      ),
    },
    {
      key: 'pods',
      header: 'Pods',
      render: (p) => {
        const running = p.pods.filter((x) => x.status.phase === 'running').length
        const bad = p.pods.filter((x) => x.status.phase === 'failed' || x.health?.status === 'unhealthy').length
        return (
          <span className="row" style={{ ['--gap' as string]: '6px', display: 'inline-flex' }}>
            <span className="tnum">
              {running}/{p.pods.length} running
            </span>
            {bad > 0 && <Badge tone="danger">{bad} with problems</Badge>}
          </span>
        )
      },
    },
  ]

  return (
    <>
      <PageHeader
        title="Projects"
        description="Group pods into a project. Each environment (production, staging, …) is a private network where pods reach each other by name."
        actions={
          canCreate && (
            <div className="row" style={{ ['--gap' as string]: '8px' }}>
              <Button icon={IconLayer} onClick={() => navigate('/deploy?compose=1')}>
                From a compose file
              </Button>
              <Button icon={IconUpload} onClick={() => setApplying(true)}>
                Apply a project file
              </Button>
              <Button variant="primary" icon={IconAdd} onClick={() => setCreating(true)}>
                New project
              </Button>
            </div>
          )
        }
      />
      <Panel flush>
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load projects" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Projects"
            columns={cols}
            rows={q.data?.projects}
            loading={q.isPending}
            rowKey={(p) => p.id}
            onRowClick={(p) => navigate(`/projects/${encodeURIComponent(p.id)}`)}
            empty={
              <EmptyState
                icon={IconLayer}
                title="No projects yet"
                description="Deploy a Docker Compose file, or create a project and put pods in it. Pods outside projects stay isolated from each other."
                actions={
                  canCreate && (
                    <Button icon={IconLayer} onClick={() => navigate('/deploy?compose=1')}>
                      Deploy a compose file
                    </Button>
                  )
                }
              />
            }
          />
        )}
      </Panel>
      {creating && <CreateProjectDialog onClose={() => setCreating(false)} />}
      {applying && <ApplyProjectFileDialog onClose={() => setApplying(false)} />}
    </>
  )
}

function CreateProjectDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const [id, setId] = useState('')
  const [description, setDescription] = useState('')
  const [staging, setStaging] = useState(false)
  const create = useMutation({
    mutationFn: () =>
      api('/projects', { method: 'POST', body: { id: id.trim(), description: description.trim(), environments: staging ? ['production', 'staging'] : ['production'] } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: pk.all })
      navigate(`/projects/${encodeURIComponent(id.trim())}`)
    },
  })
  const valid = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(id.trim())
  return (
    <Dialog
      open
      onClose={() => !create.isPending && onClose()}
      title="New project"
      onSubmit={() => valid && create.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={!valid} loading={create.isPending}>
            Create project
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
        <Field label="Name" hint="Lowercase letters, digits and '-'. Pods find each other as <name>.<project>.internal.">
          <Input mono value={id} onChange={(e) => setId(e.target.value.toLowerCase())} placeholder="shop" autoFocus />
        </Field>
        <Field label="Description" optional>
          <Input value={description} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <label className="row" style={{ ['--gap' as string]: '8px', fontSize: 13.5 }}>
          <input type="checkbox" checked={staging} onChange={(e) => setStaging(e.target.checked)} />
          Also create a staging environment
        </label>
      </div>
    </Dialog>
  )
}
