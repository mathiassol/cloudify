import { useEffect, useState } from 'react'
import { useNavigate, useParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Avatar,
  Badge,
  Button,
  Callout,
  Dialog,
  EmptyState,
  Field,
  GrantEditor,
  GrantList,
  Input,
  Menu,
  PageHeader,
  Panel,
  PasswordInput,
  SkeletonText,
  Switch,
  useConfirm,
  useToast,
} from '../components'
import { IconInfo, IconLock, IconMore, IconPassword, IconShield, IconTrash, IconUnlock, IconWarning } from '../icons'
import { api, ApiError, errorMessage } from '../lib/api'
import { formatDateTime, passwordError, pluralise, relativeTime } from '../lib/format'
import { qk } from '../lib/queries'
import { displayName, useSession } from '../lib/session'
import type { Grant, UserView } from '../lib/types'
import { RolePicker } from '../features/RolePicker'

interface UserResponse {
  user: UserView
  effectiveGrants: Grant[]
}

const sameGrants = (a: Grant[], b: Grant[]) => {
  const k = (g: Grant) => `${g.action}@${g.resource || '*'}`
  const sa = new Set(a.map(k))
  return a.length === b.length && b.every((g) => sa.has(k(g)))
}
const sameSet = (a: string[], b: string[]) => a.length === b.length && a.every((x) => b.includes(x))

export function UserDetail() {
  const { id = '' } = useParams()
  const { me, authz } = useSession()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [pwOpen, setPwOpen] = useState(false)

  const q = useQuery({ queryKey: qk.user(id), queryFn: () => api<UserResponse>(`/users/${encodeURIComponent(id)}`) })

  const patch = useMutation({
    mutationFn: (body: Record<string, unknown>) => api<UserResponse>(`/users/${encodeURIComponent(id)}`, { method: 'PATCH', body }),
    onSuccess: (r) => {
      qc.setQueryData(qk.user(id), r)
      qc.invalidateQueries({ queryKey: qk.users })
    },
  })

  if (q.isPending)
    return (
      <>
        <PageHeader title="User" back={{ to: '/users', label: 'Users' }} />
        <Panel padded>
          <SkeletonText lines={4} />
        </Panel>
      </>
    )
  if (q.isError)
    return (
      <>
        <PageHeader title="User" back={{ to: '/users', label: 'Users' }} />
        <EmptyState
          icon={IconWarning}
          title={q.error instanceof ApiError && q.error.status === 404 ? 'User not found' : 'Could not load this user'}
          description={errorMessage(q.error)}
        />
      </>
    )

  const { user: u, effectiveGrants } = q.data
  const isSelf = me?.user.id === u.id
  const canManage = authz.canAny('users.manage') && (!u.owner || !!me?.user.owner)
  const name = displayName(u)

  const save = async (body: Record<string, unknown>, done: string) => {
    try {
      await patch.mutateAsync(body)
      toast.success(done)
    } catch (e) {
      toast.error(e, 'Could not save changes')
      throw e
    }
  }

  return (
    <>
      <PageHeader
        back={{ to: '/users', label: 'Users' }}
        title={
          <span className="row" style={{ ['--gap' as string]: '14px', flexWrap: 'nowrap' }}>
            <Avatar name={name} large />
            <span style={{ minWidth: 0 }}>
              <span className="truncate" style={{ display: 'block' }}>
                {name}
              </span>
              <span className="mono muted" style={{ fontSize: 13, fontWeight: 450, letterSpacing: 0 }}>
                {u.username}
              </span>
            </span>
          </span>
        }
        actions={
          <>
            {u.owner && <Badge tone="accent">Owner</Badge>}
            {u.disabled && <Badge tone="danger">Disabled</Badge>}
            {isSelf && <Badge>You</Badge>}
            {canManage && (
              <Menu
                trigger={(p) => <Button {...p} iconOnly icon={IconMore} aria-label="User actions" />}
                items={[
                  { label: 'Set a new password', icon: IconPassword, onSelect: () => setPwOpen(true) },
                  {
                    label: 'Reset two-step verification',
                    icon: IconShield,
                    hidden: !(u.totp || u.passkeys > 0),
                    onSelect: () =>
                      confirm({
                        title: `Reset two-step verification for ${name}?`,
                        description: 'This removes their authenticator app, recovery codes and passkeys, and signs them out everywhere. If two-step verification is required they set it up again at next sign-in.',
                        confirmLabel: 'Reset',
                        onConfirm: async () => {
                          await api(`/users/${encodeURIComponent(id)}/reset-2fa`, { method: 'POST' })
                          qc.invalidateQueries({ queryKey: qk.user(id) })
                          toast.success('Two-step verification reset')
                        },
                      }),
                  },
                  { separator: true, hidden: u.owner || isSelf },
                  {
                    label: u.disabled ? 'Enable account' : 'Disable account',
                    icon: u.disabled ? IconUnlock : IconLock,
                    hidden: u.owner || isSelf,
                    onSelect: () =>
                      u.disabled
                        ? void save({ disabled: false }, 'Account enabled').catch(() => {})
                        : confirm({
                            title: `Disable ${name}?`,
                            description: 'They are signed out everywhere and cannot sign in until you enable the account again. Their access tokens stop working.',
                            confirmLabel: 'Disable',
                            onConfirm: () => patch.mutateAsync({ disabled: true }).then(() => toast.success('Account disabled')),
                          }),
                  },
                  {
                    label: 'Delete user',
                    icon: IconTrash,
                    danger: true,
                    hidden: u.owner || isSelf,
                    onSelect: () =>
                      confirm({
                        title: `Delete ${name}?`,
                        description: 'The account, its passkeys and access tokens are removed permanently. This cannot be undone.',
                        confirmLabel: 'Delete user',
                        onConfirm: async () => {
                          await api(`/users/${encodeURIComponent(id)}`, { method: 'DELETE' })
                          qc.invalidateQueries({ queryKey: qk.users })
                          toast.success('User deleted')
                          navigate('/users', { replace: true })
                        },
                      }),
                  },
                ]}
              />
            )}
          </>
        }
      />

      <div className="detail-grid">
        <div className="stack" style={{ ['--gap' as string]: '20px' }}>
          <ProfilePanel user={u} canManage={canManage} onSave={save} />
          {!u.owner && (
            <>
              <RolesPanel user={u} canManage={canManage} onSave={save} />
              <DirectGrantsPanel user={u} canManage={canManage} onSave={save} />
            </>
          )}
          <Panel title="Effective permissions" description="Everything this user can do: direct permissions plus those from their roles." flush>
            {u.owner ? (
              <div style={{ padding: '0 24px 16px' }}>
                <Callout icon={IconInfo}>The owner can do everything.</Callout>
              </div>
            ) : (
              <div style={{ padding: effectiveGrants.length ? 0 : '0 24px 16px' }}>
                <GrantList grants={effectiveGrants} empty="No permissions yet. This user only sees their own account." />
              </div>
            )}
          </Panel>
        </div>
        <Panel title="Account">
          <dl className="kv kv--stacked">
            <dt>Created</dt>
            <dd>{formatDateTime(u.createdAt)}</dd>
            <dt>Last sign-in</dt>
            <dd>{relativeTime(u.lastLoginAt)}</dd>
            <dt>Authenticator app</dt>
            <dd>{u.totp ? 'On' : 'Off'}</dd>
            <dt>Passkeys</dt>
            <dd>{u.passkeys ? pluralise(u.passkeys, 'passkey') : 'None'}</dd>
            {u.renamedFrom && (
              <>
                <dt>Renamed from</dt>
                <dd className="mono">{u.renamedFrom}</dd>
              </>
            )}
          </dl>
        </Panel>
      </div>

      <SetPasswordDialog open={pwOpen} onClose={() => setPwOpen(false)} user={u} />
      {confirmNode}
    </>
  )
}

type SaveFn = (body: Record<string, unknown>, done: string) => Promise<void>

function ProfilePanel({ user: u, canManage, onSave }: { user: UserView; canManage: boolean; onSave: SaveFn }) {
  const [name, setName] = useState(u.displayName ?? '')
  const [req, setReq] = useState(u.require2fa)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    setName(u.displayName ?? '')
    setReq(u.require2fa)
  }, [u.displayName, u.require2fa])
  const dirty = name.trim() !== (u.displayName ?? '') || req !== u.require2fa
  return (
    <Panel
      title="Profile"
      footer={
        canManage && (
          <Button
            variant="primary"
            disabled={!dirty}
            loading={busy}
            onClick={async () => {
              setBusy(true)
              const body: Record<string, unknown> = {}
              if (name.trim() !== (u.displayName ?? '')) body.displayName = name.trim()
              if (req !== u.require2fa) body.require2fa = req
              await onSave(body, 'Profile saved').catch(() => {})
              setBusy(false)
            }}
          >
            Save
          </Button>
        )
      }
    >
      <div className="stack">
        <Field label="Display name">
          <Input value={name} onChange={(e) => setName(e.target.value)} disabled={!canManage} placeholder={u.username} />
        </Field>
        <Switch
          checked={u.owner ? true : req}
          disabled={!canManage || u.owner}
          onChange={setReq}
          label="Require two-step verification"
          description={u.owner ? 'Always on for the owner.' : 'They must use an authenticator app or passkey to sign in.'}
        />
      </div>
    </Panel>
  )
}

function RolesPanel({ user: u, canManage, onSave }: { user: UserView; canManage: boolean; onSave: SaveFn }) {
  const [roles, setRoles] = useState(u.roles)
  const [busy, setBusy] = useState(false)
  useEffect(() => setRoles(u.roles), [u.roles])
  const dirty = !sameSet(roles, u.roles)
  return (
    <Panel
      title="Roles"
      description="Roles bundle permissions. Change a role and everyone who has it changes too."
      footer={
        canManage && (
          <Button
            variant="primary"
            disabled={!dirty}
            loading={busy}
            onClick={async () => {
              setBusy(true)
              await onSave({ roles }, 'Roles saved').catch(() => {})
              setBusy(false)
            }}
          >
            Save roles
          </Button>
        )
      }
    >
      <RolePicker value={roles} onChange={setRoles} disabled={!canManage} />
    </Panel>
  )
}

function DirectGrantsPanel({ user: u, canManage, onSave }: { user: UserView; canManage: boolean; onSave: SaveFn }) {
  const [grants, setGrants] = useState(u.grants)
  const [busy, setBusy] = useState(false)
  useEffect(() => setGrants(u.grants), [u.grants])
  const dirty = !sameGrants(grants, u.grants)
  return (
    <Panel
      title="Direct permissions"
      description="Permissions given to this user on their own, on top of their roles."
      footer={
        canManage && (
          <>
            {dirty && (
              <Button variant="ghost" onClick={() => setGrants(u.grants)} disabled={busy}>
                Discard
              </Button>
            )}
            <Button
              variant="primary"
              disabled={!dirty}
              loading={busy}
              onClick={async () => {
                setBusy(true)
                await onSave({ grants }, 'Permissions saved').catch(() => {})
                setBusy(false)
              }}
            >
              Save permissions
            </Button>
          </>
        )
      }
    >
      <GrantEditor value={grants} onChange={setGrants} disabled={!canManage} />
    </Panel>
  )
}

function SetPasswordDialog({ open, onClose, user }: { open: boolean; onClose: () => void; user: UserView }) {
  const toast = useToast()
  const [pw, setPw] = useState('')
  const [submitted, setSubmitted] = useState(false)
  const m = useMutation({
    mutationFn: () => api(`/users/${encodeURIComponent(user.id)}/password`, { method: 'POST', body: { password: pw } }),
    onSuccess: () => {
      toast.success('Password changed', `${displayName(user)} was signed out of other sessions.`)
      setPw('')
      setSubmitted(false)
      onClose()
    },
    onError: (e) => toast.error(e, 'Could not change password'),
  })
  const err = passwordError(pw)
  return (
    <Dialog
      open={open}
      onClose={() => !m.isPending && onClose()}
      title={`New password for ${displayName(user)}`}
      description="They are signed out everywhere and use the new password next time."
      onSubmit={() => {
        setSubmitted(true)
        if (!err) m.mutate()
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={m.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={m.isPending}>
            Set password
          </Button>
        </>
      }
    >
      <Field label="New password" hint="At least 10 characters." error={submitted ? err : null}>
        <PasswordInput autoFocus autoComplete="new-password" value={pw} onChange={(e) => setPw(e.target.value)} />
      </Field>
    </Dialog>
  )
}
