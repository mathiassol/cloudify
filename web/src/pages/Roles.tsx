import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Button,
  Dialog,
  EmptyState,
  Field,
  GrantEditor,
  Input,
  Menu,
  PageHeader,
  Panel,
  Table,
  Textarea,
  useConfirm,
  useToast,
  type Column,
} from '../components'
import { IconAdd, IconEdit, IconMore, IconRoles, IconTrash } from '../icons'
import { api } from '../lib/api'
import { formatDate, pluralise } from '../lib/format'
import { qk, useRoles, useUsers } from '../lib/queries'
import { useAuthz } from '../lib/session'
import type { Grant, Role } from '../lib/types'

export function Roles() {
  const roles = useRoles()
  const authz = useAuthz()
  const users = useUsers(authz.canAny('users.view'))
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [editing, setEditing] = useState<Role | 'new' | null>(null)
  const canManage = authz.canAny('roles.manage')
  const members = (id: string) => users.data?.filter((u) => u.roles.includes(id)).length

  const columns: Column<Role>[] = [
    {
      key: 'name',
      header: 'Role',
      primary: true,
      render: (r) => (
        <div style={{ minWidth: 0 }}>
          <div style={{ fontWeight: 550 }}>{r.name}</div>
          {r.description && <div className="muted truncate" style={{ fontSize: 12.5, maxWidth: 420 }}>{r.description}</div>}
        </div>
      ),
    },
    { key: 'grants', header: 'Permissions', render: (r) => pluralise(r.grants.length, 'permission') },
    ...(users.data ? [{ key: 'members', header: 'Members', render: (r: Role) => pluralise(members(r.id) ?? 0, 'user') }] : []),
    { key: 'created', header: 'Created', hideOnMobile: true, render: (r) => <span className="muted">{formatDate(r.createdAt)}</span> },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (r) =>
        canManage && (
          <Menu
            trigger={(p) => <Button {...p} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${r.name}`} />}
            items={[
              { label: 'Edit', icon: IconEdit, onSelect: () => setEditing(r) },
              {
                label: 'Delete',
                icon: IconTrash,
                danger: true,
                onSelect: () =>
                  confirm({
                    title: `Delete the ${r.name} role?`,
                    description: `Everyone with this role loses its permissions${members(r.id) ? ` (${pluralise(members(r.id)!, 'user')})` : ''}.`,
                    confirmLabel: 'Delete role',
                    onConfirm: async () => {
                      await api(`/roles/${encodeURIComponent(r.id)}`, { method: 'DELETE' })
                      qc.invalidateQueries({ queryKey: qk.roles })
                      qc.invalidateQueries({ queryKey: qk.users })
                      toast.success('Role deleted')
                    },
                  }),
              },
            ]}
          />
        ),
    },
  ]

  return (
    <>
      <PageHeader
        title="Roles"
        description="Named sets of permissions. Give a role to several people instead of editing each of them."
        actions={
          canManage && (
            <Button variant="primary" icon={IconAdd} onClick={() => setEditing('new')}>
              New role
            </Button>
          )
        }
      />
      <Panel flush>
        <Table
          caption="Roles"
          columns={columns}
          rows={roles.data}
          loading={roles.isPending}
          rowKey={(r) => r.id}
          onRowClick={canManage ? (r) => setEditing(r) : undefined}
          empty={
            <EmptyState
              icon={IconRoles}
              title="No roles yet"
              description="For example, a Minecraft admins role that can start, stop and manage files of one pod."
              actions={
                canManage && (
                  <Button variant="primary" icon={IconAdd} onClick={() => setEditing('new')}>
                    New role
                  </Button>
                )
              }
            />
          }
        />
      </Panel>
      <RoleDialog role={editing} onClose={() => setEditing(null)} />
      {confirmNode}
    </>
  )
}

function RoleDialog({ role, onClose }: { role: Role | 'new' | null; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const isNew = role === 'new'
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [grants, setGrants] = useState<Grant[]>([])
  const [submitted, setSubmitted] = useState(false)

  useEffect(() => {
    if (!role) return
    setSubmitted(false)
    if (role === 'new') {
      setName('')
      setDescription('')
      setGrants([])
    } else {
      setName(role.name)
      setDescription(role.description ?? '')
      setGrants(role.grants)
    }
  }, [role])

  const m = useMutation({
    mutationFn: () => {
      const body = { name: name.trim(), description: description.trim(), grants }
      return isNew ? api('/roles', { method: 'POST', body }) : api(`/roles/${encodeURIComponent((role as Role).id)}`, { method: 'PATCH', body })
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: qk.roles })
      qc.invalidateQueries({ queryKey: ['users'] })
      toast.success(isNew ? 'Role created' : 'Role saved')
      onClose()
    },
    onError: (e) => toast.error(e, isNew ? 'Could not create role' : 'Could not save role'),
  })

  const nameErr = !name.trim() ? 'Give the role a name.' : name.trim().length > 48 ? 'Use at most 48 characters.' : null

  return (
    <Dialog
      open={role !== null}
      onClose={() => !m.isPending && onClose()}
      title={isNew ? 'New role' : `Edit ${(role as Role | null)?.name ?? 'role'}`}
      wide
      onSubmit={() => {
        setSubmitted(true)
        if (!nameErr) m.mutate()
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={m.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={m.isPending}>
            {isNew ? 'Create role' : 'Save role'}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label="Name" error={submitted ? nameErr : null}>
          <Input autoFocus value={name} maxLength={48} onChange={(e) => setName(e.target.value)} placeholder="Minecraft admins" />
        </Field>
        <Field label="Description" optional>
          <Textarea rows={2} value={description} onChange={(e) => setDescription(e.target.value)} placeholder="What people with this role can do" />
        </Field>
        <div className="field">
          <span className="field__label">Permissions</span>
          <GrantEditor value={grants} onChange={setGrants} />
        </div>
      </div>
    </Dialog>
  )
}
