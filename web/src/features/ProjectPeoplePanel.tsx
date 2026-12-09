import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Dialog, Field, Input, Panel, Select, SkeletonText, Table, useConfirm, useToast, type Column } from '../components'
import { IconTrash, IconUserAdd, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { useUsers } from '../lib/queries'
import { useAuthz } from '../lib/session'

interface Member {
  userId: string
  username: string
  displayName?: string
  environment?: string
  level: string
  actions: string[]
}

interface AccessView {
  members: Member[]
  roles: { roleId: string; name: string; environment?: string; actions: string[] }[]
  environments: string[]
}

const LEVELS: { key: string; label: string; description: string }[] = [
  { key: 'viewer', label: 'Viewer', description: 'Sees pods, logs, endpoints and secret names.' },
  { key: 'developer', label: 'Developer', description: 'Also creates, changes, starts and stops pods, uses the terminal and files, and sets secrets and endpoints.' },
  { key: 'admin', label: 'Admin', description: 'Also deletes pods, reads secret values and decides who else gets access.' },
]

const accessKey = (project: string) => ['access', 'projects', project] as const

/** Project → People: who can use the project or one of its environments. */
export function ProjectPeoplePanel({ project }: { project: string }) {
  const authz = useAuthz()
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [adding, setAdding] = useState(false)
  const q = useQuery({
    queryKey: accessKey(project),
    queryFn: () => api<AccessView>(`/access/projects/${encodeURIComponent(project)}`, { quiet: true }),
    retry: false,
  })
  const remove = useMutation({
    mutationFn: (m: Member) =>
      api(`/access/projects/${encodeURIComponent(project)}`, { method: 'PUT', body: { userId: m.userId, environment: m.environment ?? '', level: '' } }),
    onSuccess: (_, m) => {
      qc.invalidateQueries({ queryKey: accessKey(project) })
      toast.success(`${m.displayName || m.username} no longer has this access`)
    },
    onError: (e) => toast.error(e, 'Could not remove access'),
  })
  // Hidden for people who may not share (the API answers 403).
  if (q.isError) return null
  const canShare = (env?: string) =>
    authz.can('users.manage') || authz.can('projects.access', env ? `project:${project}/${env}` : `project:${project}`)
  const columns: Column<Member>[] = [
    { key: 'who', header: 'Person', primary: true, render: (m) => <strong>{m.displayName || m.username}</strong> },
    { key: 'scope', header: 'Where', render: (m) => (m.environment ? <Badge>{m.environment}</Badge> : <span className="muted">Whole project</span>) },
    {
      key: 'level',
      header: 'Access',
      render: (m) => (m.level === 'custom' ? <span className="mono muted" title={m.actions.join(', ')}>custom</span> : LEVELS.find((l) => l.key === m.level)?.label),
    },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (m) =>
        canShare(m.environment) && (
          <Button
            size="sm"
            variant="ghost"
            icon={IconTrash}
            aria-label={`Remove ${m.username}`}
            onClick={() =>
              confirm({
                title: `Remove ${m.displayName || m.username}?`,
                description: 'They keep any access they have in other ways, such as roles.',
                confirmLabel: 'Remove',
                variant: 'danger',
                onConfirm: () => remove.mutateAsync(m),
              })
            }
          />
        ),
    },
  ]
  return (
    <Panel
      title="People"
      description="Give people access to this project or one environment, without access to anything else."
      actions={
        q.data && (
          <Button size="sm" icon={IconUserAdd} onClick={() => setAdding(true)}>
            Add person
          </Button>
        )
      }
      flush={!!q.data?.members.length}
    >
      {q.isPending ? (
        <SkeletonText lines={2} />
      ) : q.data.members.length === 0 ? (
        <p className="muted" style={{ margin: 0, fontSize: 13.5 }}>
          Nobody has been given access through the project yet. The owner and people with cluster-wide permissions can always use it.
        </p>
      ) : (
        <Table caption="People with access" columns={columns} rows={q.data.members} rowKey={(m) => `${m.userId}/${m.environment ?? ''}`} />
      )}
      {!!q.data?.roles.length && (
        <p className="muted" style={{ fontSize: 13, margin: '12px 16px' }}>
          Roles with access here: {q.data.roles.map((r) => (r.environment ? `${r.name} (${r.environment})` : r.name)).join(', ')}.
        </p>
      )}
      {adding && q.data && <AddPersonDialog project={project} environments={q.data.environments} canShare={canShare} onClose={() => setAdding(false)} />}
      {confirmNode}
    </Panel>
  )
}

function AddPersonDialog({
  project,
  environments,
  canShare,
  onClose,
}: {
  project: string
  environments: string[]
  canShare: (env?: string) => boolean
  onClose: () => void
}) {
  const authz = useAuthz()
  const qc = useQueryClient()
  const toast = useToast()
  const users = useUsers(authz.can('users.view'))
  const [user, setUser] = useState('')
  const [env, setEnv] = useState(canShare() ? '' : (environments.find((e) => canShare(e)) ?? ''))
  const [level, setLevel] = useState('developer')
  const save = useMutation({
    mutationFn: () =>
      api(`/access/projects/${encodeURIComponent(project)}`, {
        method: 'PUT',
        body: { ...(users.data ? { userId: user } : { username: user.trim() }), environment: env, level },
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: accessKey(project) })
      toast.success('Access given')
      onClose()
    },
  })
  return (
    <Dialog
      open
      onClose={() => !save.isPending && onClose()}
      title={`Give access to ${project}`}
      description="Permissions apply to the pods, secrets and endpoints of the project, now and later."
      onSubmit={() => user.trim() && save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!user.trim()}>
            Give access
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
        <Field label="Person" hint={users.data ? undefined : 'Their user name.'}>
          {users.data ? (
            <Select value={user} onChange={(e) => setUser(e.target.value)}>
              <option value="">Choose…</option>
              {users.data
                .filter((u) => !u.owner && !u.disabled)
                .map((u) => (
                  <option key={u.id} value={u.id}>
                    {u.displayName ? `${u.displayName} (${u.username})` : u.username}
                  </option>
                ))}
            </Select>
          ) : (
            <Input value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" />
          )}
        </Field>
        <Field label="Where">
          <Select value={env} onChange={(e) => setEnv(e.target.value)}>
            {canShare() && <option value="">The whole project</option>}
            {environments.filter((e) => canShare(e)).map((e) => (
              <option key={e} value={e}>
                Only {e}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Access">
          <Select value={level} onChange={(e) => setLevel(e.target.value)}>
            {LEVELS.map((l) => (
              <option key={l.key} value={l.key}>
                {l.label}
              </option>
            ))}
          </Select>
        </Field>
        <p className="muted" style={{ margin: 0, fontSize: 13 }}>
          {LEVELS.find((l) => l.key === level)?.description} You can only give permissions you hold yourself.
        </p>
      </div>
    </Dialog>
  )
}
