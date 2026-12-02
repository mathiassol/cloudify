import { useState } from 'react'
import { useNavigate } from 'react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Avatar,
  Badge,
  Button,
  Dialog,
  EmptyState,
  Field,
  GrantEditor,
  Input,
  PageHeader,
  Panel,
  PasswordInput,
  StatusDot,
  Switch,
  Table,
  useToast,
  type Column,
} from '../components'
import { IconUserAdd, IconUsers, IconInvites } from '../icons'
import { api } from '../lib/api'
import { passwordError, relativeTime, usernameError } from '../lib/format'
import { qk, useRoles, useUsers } from '../lib/queries'
import { displayName, useAuthz } from '../lib/session'
import type { Grant, UserView } from '../lib/types'
import { RolePicker } from '../features/RolePicker'

export function Users() {
  const users = useUsers()
  const roles = useRoles()
  const authz = useAuthz()
  const navigate = useNavigate()
  const [creating, setCreating] = useState(false)
  const canManage = authz.canAny('users.manage')
  const roleName = (id: string) => roles.data?.find((r) => r.id === id)?.name ?? id

  const columns: Column<UserView>[] = [
    {
      key: 'user',
      header: 'User',
      primary: true,
      render: (u) => (
        <div className="row" style={{ flexWrap: 'nowrap', ['--gap' as string]: '12px' }}>
          <Avatar name={displayName(u)} />
          <div style={{ minWidth: 0 }}>
            <div className="truncate" style={{ fontWeight: 550 }}>
              {displayName(u)}
            </div>
            <div className="mono muted truncate" style={{ fontSize: 12 }}>
              {u.username}
            </div>
          </div>
        </div>
      ),
    },
    {
      key: 'roles',
      header: 'Roles',
      render: (u) =>
        u.owner ? (
          <Badge tone="accent">Owner</Badge>
        ) : u.roles.length ? (
          <span className="row" style={{ ['--gap' as string]: '4px', justifyContent: 'inherit' }}>
            {u.roles.map((r) => (
              <Badge key={r}>{roleName(r)}</Badge>
            ))}
          </span>
        ) : (
          <span className="subtle">None</span>
        ),
    },
    {
      key: '2fa',
      header: 'Two-step',
      render: (u) => {
        const on = u.totp || u.passkeys > 0
        return <StatusDot tone={on ? 'success' : u.require2fa ? 'warning' : 'neutral'} label={on ? 'On' : u.require2fa ? 'Pending' : 'Off'} />
      },
    },
    { key: 'last', header: 'Last sign-in', render: (u) => <span className="muted">{relativeTime(u.lastLoginAt)}</span> },
    {
      key: 'status',
      header: 'Status',
      render: (u) => (u.disabled ? <Badge tone="danger">Disabled</Badge> : <Badge tone="success">Active</Badge>),
    },
  ]

  return (
    <>
      <PageHeader
        title="Users"
        description="Everyone who can sign in to this Cloudify, and what they are allowed to do."
        actions={
          canManage && (
            <>
              {authz.canAny('invites.manage') && (
                <Button icon={IconInvites} onClick={() => navigate('/invites')}>
                  Invite
                </Button>
              )}
              <Button variant="primary" icon={IconUserAdd} onClick={() => setCreating(true)}>
                Add user
              </Button>
            </>
          )
        }
      />
      <Panel flush>
        <Table
          caption="Users"
          columns={columns}
          rows={users.data}
          loading={users.isPending}
          rowKey={(u) => u.id}
          onRowClick={(u) => navigate(`/users/${u.id}`)}
          empty={<EmptyState icon={IconUsers} title="No users yet" />}
        />
      </Panel>
      <CreateUserDialog open={creating} onClose={() => setCreating(false)} onCreated={(u) => navigate(`/users/${u.id}`)} />
    </>
  )
}

function CreateUserDialog({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: (u: UserView) => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [form, setForm] = useState({ username: '', displayName: '', password: '', require2fa: false })
  const [roles, setRoles] = useState<string[]>([])
  const [grants, setGrants] = useState<Grant[]>([])
  const [showGrants, setShowGrants] = useState(false)
  const [submitted, setSubmitted] = useState(false)

  const reset = () => {
    setForm({ username: '', displayName: '', password: '', require2fa: false })
    setRoles([])
    setGrants([])
    setShowGrants(false)
    setSubmitted(false)
  }

  const create = useMutation({
    mutationFn: () => api<{ user: UserView }>('/users', { method: 'POST', body: { ...form, displayName: form.displayName.trim(), roles, grants } }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: qk.users })
      toast.success('User created', `${r.user.username} can sign in now.`)
      reset()
      onClose()
      onCreated(r.user)
    },
    onError: (e) => toast.error(e, 'Could not create user'),
  })

  const uErr = usernameError(form.username)
  const pErr = passwordError(form.password)

  return (
    <Dialog
      open={open}
      onClose={() => !create.isPending && onClose()}
      title="Add user"
      description="Create an account and share the password with them. To let someone pick their own password, send an invite instead."
      wide
      onSubmit={() => {
        setSubmitted(true)
        if (!uErr && !pErr) create.mutate()
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={create.isPending}>
            Create user
          </Button>
        </>
      }
    >
      <div className="stack">
        <div className="form-grid">
          <Field label="Username" error={submitted || form.username ? uErr : null}>
            <Input
              autoFocus
              autoCapitalize="off"
              spellCheck={false}
              autoComplete="off"
              value={form.username}
              onChange={(e) => setForm({ ...form, username: e.target.value.toLowerCase().replace(/\s/g, '') })}
            />
          </Field>
          <Field label="Display name" optional>
            <Input autoComplete="off" value={form.displayName} onChange={(e) => setForm({ ...form, displayName: e.target.value })} />
          </Field>
        </div>
        <Field label="Initial password" hint="At least 10 characters. They can change it from their account page." error={submitted ? pErr : null}>
          <PasswordInput autoComplete="new-password" value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
        </Field>
        <Switch
          checked={form.require2fa}
          onChange={(v) => setForm({ ...form, require2fa: v })}
          label="Require two-step verification"
          description="They must set up an authenticator app or passkey at first sign-in."
        />
        <div className="field">
          <span className="field__label">Roles</span>
          <RolePicker value={roles} onChange={setRoles} />
        </div>
        {showGrants ? (
          <div className="field">
            <span className="field__label">Direct permissions</span>
            <GrantEditor value={grants} onChange={setGrants} />
          </div>
        ) : (
          <div>
            <button type="button" className="link-btn" onClick={() => setShowGrants(true)}>
              Add individual permissions
            </button>
          </div>
        )}
      </div>
    </Dialog>
  )
}
