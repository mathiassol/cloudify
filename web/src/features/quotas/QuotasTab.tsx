import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Callout, Dialog, EmptyState, Field, Input, Menu, Meter, Panel, Select, useToast } from '../../components'
import { IconAdd, IconEdit, IconMore, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { useUsers } from '../../lib/queries'
import { pk, type Project } from '../../lib/projects'

interface Quota {
  id: string
  pods?: number
  cpu?: number
  memoryMB?: number
  diskGB?: number
  used: { pods: number; cpu: number; memoryMB: number; diskGB: number }
}

const key = ['quotas']

/** Settings → Quotas: caps per user (what they create) and per project. */
export function QuotasTab() {
  const q = useQuery({ queryKey: key, queryFn: () => api<{ quotas: Quota[] }>('/quotas').then((r) => r.quotas ?? []) })
  const users = useUsers()
  const projects = useQuery({ queryKey: pk.all, queryFn: () => api<{ projects: Project[] }>('/projects').then((r) => r.projects ?? []) })
  const [editing, setEditing] = useState<Quota | 'new' | null>(null)
  const qc = useQueryClient()
  const toast = useToast()
  const remove = useMutation({
    mutationFn: (id: string) => api(`/quotas/${encodeURIComponent(id)}`, { method: 'DELETE' }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
    onError: (e) => toast.error(e, 'Could not remove the quota'),
  })
  const label = (id: string) => {
    const [kind, k] = id.split(':')
    if (kind === 'user') return `User ${users.data?.find((u) => u.id === k)?.username ?? k}`
    return `Project ${k}`
  }
  return (
    <Panel
      title="Quotas"
      description="Caps on what a user creates and what a project holds. Copies count. A change that goes past a cap is refused; nothing running is stopped."
      actions={
        <Button size="sm" variant="primary" icon={IconAdd} onClick={() => setEditing('new')}>
          Add quota
        </Button>
      }
    >
      {q.isError ? (
        <EmptyState compact icon={IconWarning} title="Could not load quotas" description={errorMessage(q.error)} />
      ) : q.data && q.data.length === 0 ? (
        <EmptyState compact icon={IconAdd} title="No quotas" description="Everyone may create as much as the servers hold." />
      ) : (
        <div className="stack">
          {(q.data ?? []).map((x) => (
            <div key={x.id} className="stack" style={{ ['--gap' as string]: '8px' }}>
              <div className="row" style={{ justifyContent: 'space-between' }}>
                <strong>{label(x.id)}</strong>
                <Menu
                  trigger={(t) => <Button {...t} size="sm" variant="ghost" iconOnly icon={IconMore} aria-label={`Actions for ${label(x.id)}`} />}
                  items={[
                    { label: 'Edit', icon: IconEdit, onSelect: () => setEditing(x) },
                    { label: 'Remove', icon: IconTrash, danger: true, onSelect: () => remove.mutate(x.id) },
                  ]}
                />
              </div>
              <div className="form-grid">
                {!!x.pods && <Meter label="Pods" detail={`${x.used.pods} of ${x.pods}`} value={x.used.pods / x.pods} />}
                {!!x.cpu && <Meter label="CPU" detail={`${x.used.cpu} of ${x.cpu} cores`} value={x.used.cpu / x.cpu} />}
                {!!x.memoryMB && <Meter label="Memory" detail={`${x.used.memoryMB} of ${x.memoryMB} MB`} value={x.used.memoryMB / x.memoryMB} />}
                {!!x.diskGB && <Meter label="Disk" detail={`${x.used.diskGB} of ${x.diskGB} GB`} value={x.used.diskGB / x.diskGB} />}
              </div>
            </div>
          ))}
        </div>
      )}
      {editing && (
        <QuotaDialog
          quota={editing === 'new' ? null : editing}
          users={(users.data ?? []).filter((u) => !u.owner).map((u) => ({ id: u.id, name: u.username }))}
          projects={(projects.data ?? []).map((p) => p.id)}
          label={label}
          onClose={() => setEditing(null)}
        />
      )}
    </Panel>
  )
}

function QuotaDialog({
  quota,
  users,
  projects,
  label,
  onClose,
}: {
  quota: Quota | null
  users: { id: string; name: string }[]
  projects: string[]
  label: (id: string) => string
  onClose: () => void
}) {
  const qc = useQueryClient()
  const toast = useToast()
  const [target, setTarget] = useState(quota?.id ?? (users[0] ? `user:${users[0].id}` : projects[0] ? `project:${projects[0]}` : ''))
  const [v, setV] = useState({
    pods: quota?.pods ? String(quota.pods) : '',
    cpu: quota?.cpu ? String(quota.cpu) : '',
    memoryMB: quota?.memoryMB ? String(quota.memoryMB) : '',
    diskGB: quota?.diskGB ? String(quota.diskGB) : '',
  })
  const save = useMutation({
    mutationFn: () =>
      api(`/quotas/${encodeURIComponent(target)}`, {
        method: 'PUT',
        body: { pods: Number(v.pods) || 0, cpu: Number(v.cpu) || 0, memoryMB: Number(v.memoryMB) || 0, diskGB: Number(v.diskGB) || 0 },
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: key })
      toast.success('Quota saved')
      onClose()
    },
  })
  const num = (k: keyof typeof v, lbl: string, hint: string, step = 1) => (
    <Field label={lbl} optional hint={hint}>
      <Input type="number" min={0} step={step} value={v[k]} onChange={(e) => setV({ ...v, [k]: e.target.value })} placeholder="No cap" />
    </Field>
  )
  return (
    <Dialog
      open
      onClose={() => !save.isPending && onClose()}
      title={quota ? `Quota for ${label(quota.id)}` : 'Add a quota'}
      description="Empty fields have no cap. With a CPU, memory or disk cap, new pods need that limit set."
      onSubmit={() => target && save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!target}>
            Save quota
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
        {!quota && (
          <Field label="For">
            <Select value={target} onChange={(e) => setTarget(e.target.value)}>
              {users.map((u) => (
                <option key={u.id} value={`user:${u.id}`}>
                  User {u.name}
                </option>
              ))}
              {projects.map((p) => (
                <option key={p} value={`project:${p}`}>
                  Project {p}
                </option>
              ))}
            </Select>
          </Field>
        )}
        <div className="form-grid">
          {num('pods', 'Pods', 'Copies count.')}
          {num('cpu', 'CPU cores', 'Summed CPU limits.', 0.25)}
          {num('memoryMB', 'Memory (MB)', 'Summed memory limits.', 256)}
          {num('diskGB', 'Disk (GB)', 'Summed disk budgets.')}
        </div>
      </div>
    </Dialog>
  )
}
