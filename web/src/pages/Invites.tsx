import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  CopyField,
  Dialog,
  EmptyState,
  Field,
  GrantEditor,
  Input,
  PageHeader,
  Panel,
  Select,
  Switch,
  Table,
  useConfirm,
  useToast,
  type Column,
  type Tone,
} from '../components'
import { IconAdd, IconInvites, IconWarning } from '../icons'
import { api } from '../lib/api'
import { formatDateTime, isPast, relativeTime } from '../lib/format'
import { qk, useRoles, useUsers } from '../lib/queries'
import { useAuthz } from '../lib/session'
import type { Grant, Invite } from '../lib/types'
import { RolePicker } from '../features/RolePicker'

function inviteStatus(i: Invite): { label: string; tone: Tone } {
  if (i.usedAt) return { label: 'Used', tone: 'neutral' }
  if (i.revoked) return { label: 'Revoked', tone: 'danger' }
  if (isPast(i.expiresAt)) return { label: 'Expired', tone: 'neutral' }
  return { label: 'Active', tone: 'success' }
}

export function Invites() {
  const qc = useQueryClient()
  const toast = useToast()
  const authz = useAuthz()
  const users = useUsers(authz.canAny('users.view'))
  const roles = useRoles()
  const [confirm, confirmNode] = useConfirm()
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<{ url: string; note?: string } | null>(null)
  const invites = useQuery({ queryKey: qk.invites, queryFn: () => api<{ invites: Invite[] }>('/invites').then((r) => r.invites ?? []) })

  const userName = (id?: string) => {
    const u = users.data?.find((x) => x.id === id)
    return u ? u.displayName || u.username : undefined
  }
  const roleNames = (ids?: string[]) => (ids ?? []).map((id) => roles.data?.find((r) => r.id === id)?.name ?? id)

  const columns: Column<Invite>[] = [
    {
      key: 'note',
      header: 'Invite',
      primary: true,
      render: (i) => (
        <div style={{ minWidth: 0 }}>
          <div style={{ fontWeight: 550 }}>{i.note || 'Untitled invite'}</div>
          <div className="muted" style={{ fontSize: 12.5 }}>
            {[
              ...roleNames(i.roles),
              i.grants?.length ? `${i.grants.length} direct permission${i.grants.length === 1 ? '' : 's'}` : null,
              i.require2fa ? 'Two-step required' : null,
            ]
              .filter(Boolean)
              .join(', ') || 'No access yet'}
          </div>
        </div>
      ),
    },
    {
      key: 'status',
      header: 'Status',
      render: (i) => {
        const s = inviteStatus(i)
        return <Badge tone={s.tone}>{s.label}</Badge>
      },
    },
    {
      key: 'when',
      header: 'Expires / used',
      render: (i) =>
        i.usedAt ? (
          <span className="muted">
            {userName(i.usedBy) ? `By ${userName(i.usedBy)}, ` : ''}
            {relativeTime(i.usedAt).toLowerCase()}
          </span>
        ) : (
          <span className="muted" title={formatDateTime(i.expiresAt)}>
            {relativeTime(i.expiresAt)}
          </span>
        ),
    },
    { key: 'created', header: 'Created', hideOnMobile: true, render: (i) => <span className="muted">{relativeTime(i.createdAt)}</span> },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (i) =>
        inviteStatus(i).label === 'Active' && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() =>
              confirm({
                title: 'Revoke this invite?',
                description: 'The link stops working immediately.',
                confirmLabel: 'Revoke',
                onConfirm: async () => {
                  await api(`/invites/${encodeURIComponent(i.id)}`, { method: 'DELETE' })
                  qc.invalidateQueries({ queryKey: qk.invites })
                  toast.success('Invite revoked')
                },
              })
            }
          >
            Revoke
          </Button>
        ),
    },
  ]

  return (
    <>
      <PageHeader
        title="Invites"
        description="One-time links that let someone create their own account. New accounts start with no access unless you choose roles or permissions here."
        actions={
          <Button variant="primary" icon={IconAdd} onClick={() => setCreating(true)}>
            Create invite
          </Button>
        }
      />
      <Panel flush>
        <Table
          caption="Invites"
          columns={columns}
          rows={invites.data}
          loading={invites.isPending}
          rowKey={(i) => i.id}
          empty={
            <EmptyState
              icon={IconInvites}
              title="No invites yet"
              description="Create a link and send it to a friend. They pick a username and password, and you decide what they can do."
              actions={
                <Button variant="primary" icon={IconAdd} onClick={() => setCreating(true)}>
                  Create invite
                </Button>
              }
            />
          }
        />
      </Panel>
      <CreateInviteDialog
        open={creating}
        onClose={() => setCreating(false)}
        onCreated={(r) => {
          setCreating(false)
          setCreated(r)
        }}
      />
      <Dialog
        open={!!created}
        onClose={() => setCreated(null)}
        title="Invite link ready"
        description={created?.note ? `For ${created.note}.` : undefined}
        footer={
          <Button variant="primary" onClick={() => setCreated(null)}>
            Done
          </Button>
        }
      >
        {created && (
          <div className="stack">
            <CopyField value={created.url} wrap large label="Copy link" />
            <Callout icon={IconWarning} tone="warning">
              Copy it now. For security the link is shown only once and works for a single account.
            </Callout>
          </div>
        )}
      </Dialog>
      {confirmNode}
    </>
  )
}

const EXPIRY = [
  { hours: 24, label: '1 day' },
  { hours: 72, label: '3 days' },
  { hours: 168, label: '7 days' },
  { hours: 720, label: '30 days' },
]

function CreateInviteDialog({
  open,
  onClose,
  onCreated,
}: {
  open: boolean
  onClose: () => void
  onCreated: (r: { url: string; note?: string }) => void
}) {
  const qc = useQueryClient()
  const toast = useToast()
  const [note, setNote] = useState('')
  const [hours, setHours] = useState(72)
  const [require2fa, setRequire2fa] = useState(false)
  const [roles, setRoles] = useState<string[]>([])
  const [grants, setGrants] = useState<Grant[]>([])
  const [showGrants, setShowGrants] = useState(false)

  const m = useMutation({
    mutationFn: () =>
      api<{ invite: Invite; token: string; url: string }>('/invites', {
        method: 'POST',
        body: { note: note.trim(), expiresInHours: hours, require2fa, roles, grants },
      }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: qk.invites })
      onCreated({ url: r.url, note: note.trim() || undefined })
      setNote('')
      setRoles([])
      setGrants([])
      setRequire2fa(false)
      setShowGrants(false)
    },
    onError: (e) => toast.error(e, 'Could not create invite'),
  })

  return (
    <Dialog
      open={open}
      onClose={() => !m.isPending && onClose()}
      title="Create invite"
      description="You'll get a link to send. Whoever opens it first can create one account."
      wide
      onSubmit={() => m.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={m.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={m.isPending}>
            Create link
          </Button>
        </>
      }
    >
      <div className="stack">
        <div className="form-grid">
          <Field label="Who is it for?" optional hint="A note for yourself, for example their name.">
            <Input autoFocus value={note} maxLength={120} onChange={(e) => setNote(e.target.value)} placeholder="Sam from the Minecraft server" />
          </Field>
          <Field label="Link expires after">
            <Select value={hours} onChange={(e) => setHours(Number(e.target.value))}>
              {EXPIRY.map((x) => (
                <option key={x.hours} value={x.hours}>
                  {x.label}
                </option>
              ))}
            </Select>
          </Field>
        </div>
        <Switch
          checked={require2fa}
          onChange={setRequire2fa}
          label="Require two-step verification"
          description="They set up an authenticator app or passkey right after creating their account."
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
