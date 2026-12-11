import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Avatar,
  Badge,
  Button,
  Checkbox,
  CopyField,
  Dialog,
  Field,
  Input,
  Segmented,
  Select,
  Skeleton,
  useConfirm,
  useGrantCatalog,
  useToast,
} from '../../components'
import { IconLink, IconUserAdd } from '../../icons'
import { api } from '../../lib/api'
import { makeAuthz, matchAction, matchResource } from '../../lib/authz'
import { qk, useRoles, useUsers } from '../../lib/queries'
import { displayName, useSession } from '../../lib/session'
import type { Grant, Role, UserView } from '../../lib/types'
import type { Pod } from '../../lib/workloads'

type PresetKey = 'full' | 'game' | 'files' | 'view' | 'custom'

const PRESETS: Record<Exclude<PresetKey, 'custom'>, { label: string; description: string; actions: string[] }> = {
  full: {
    label: 'Full access',
    description: 'Everything for this pod: start and stop, settings, files, terminal, logs and delete. Can see its endpoints.',
    actions: ['pods.*', 'endpoints.view'],
  },
  game: {
    label: 'Game server',
    description: 'Start, stop and restart, type console commands, read logs and manage files. Can’t change settings, open a shell or delete the pod.',
    actions: ['pods.view', 'pods.logs', 'pods.power', 'pods.console', 'pods.files.read', 'pods.files.write'],
  },
  files: {
    label: 'Files & terminal',
    description: 'Upload and edit files, use the terminal and read logs. Can’t change settings, stop or delete the pod.',
    actions: ['pods.view', 'pods.logs', 'pods.terminal', 'pods.files.read', 'pods.files.write'],
  },
  view: {
    label: 'View only',
    description: 'See the pod’s status and read its logs.',
    actions: ['pods.view', 'pods.logs'],
  },
}

const POD_PREFIXES = ['pods.', 'endpoints.', 'secrets.']
const touchesPods = (action: string) => action === '*' || POD_PREFIXES.some((p) => action.startsWith(p) || matchAction(action, `${p}view`))

/** Grants the principal holds that apply to this pod (any pod-related action). */
function podGrants(grants: Grant[], res: string): Grant[] {
  return grants.filter((g) => touchesPods(g.action) && matchResource(g.resource, res))
}

/** Short description of what a set of grants lets someone do with the pod. */
function describeAccess(grants: Grant[], res: string): string {
  const a = makeAuthz(false, grants)
  if (a.can('pods.manage', res) && a.can('pods.delete', res)) return 'Full access'
  if (a.can('pods.manage', res)) return 'Can manage'
  if (a.can('pods.console', res) && a.can('pods.power', res)) return 'Game server'
  if (a.can('pods.files.write', res) || a.can('pods.terminal', res)) return 'Files & terminal'
  if (a.can('pods.view', res)) return 'Can view'
  return 'Limited access'
}

export function ShareDialog({ pod, open, onClose }: { pod: Pod; open: boolean; onClose: () => void }) {
  const { authz } = useSession()
  const canInvite = authz.can('invites.manage')
  const canUsers = authz.can('users.manage')
  const [mode, setMode] = useState<'invite' | 'user'>(canInvite ? 'invite' : 'user')
  const [preset, setPreset] = useState<PresetKey>(pod.console ? 'game' : 'files')
  const [custom, setCustom] = useState<string[]>(['pods.view'])
  const res = `pod:${pod.name}`
  const actions = preset === 'custom' ? custom : PRESETS[preset].actions
  const grants: Grant[] = actions.map((action) => ({ action, resource: res }))

  return (
    <Dialog open={open} onClose={onClose} wide title={`Share ${pod.name}`} description="Give someone access to just this pod. They won’t see your other pods or servers.">
      <div className="stack" style={{ ['--gap' as string]: '22px' }}>
        <div className="field">
          <span className="field__label">What they can do</span>
          <div className="share-presets" role="radiogroup" aria-label="Access level">
            {(['full', ...(pod.console ? (['game'] as const) : []), 'files', 'view', 'custom'] as const).map((k) => (
              <button key={k} type="button" role="radio" aria-checked={preset === k} className="iso-card" onClick={() => setPreset(k)}>
                <span className="iso-card__title">{k === 'custom' ? 'Custom' : PRESETS[k].label}</span>
                <span className="iso-card__desc">{k === 'custom' ? 'Pick exactly which permissions they get on this pod.' : PRESETS[k].description}</span>
              </button>
            ))}
          </div>
          {preset === 'custom' && <PodPermissionPicker value={custom} onChange={setCustom} />}
        </div>

        {canInvite && canUsers && (
          <Segmented<'invite' | 'user'>
            label="How to share"
            value={mode}
            onChange={setMode}
            options={[
              { key: 'invite', label: 'Invite link', icon: IconLink },
              { key: 'user', label: 'Existing user', icon: IconUserAdd },
            ]}
          />
        )}
        {mode === 'invite' && canInvite ? (
          <InviteSection pod={pod} grants={grants} disabled={!grants.length} />
        ) : canUsers ? (
          <UserSection pod={pod} grants={grants} disabled={!grants.length} />
        ) : null}

        {authz.can('users.view') && <PeopleWithAccess pod={pod} canEdit={canUsers} />}
      </div>
    </Dialog>
  )
}

const ORDER = ['pods.view', 'pods.logs', 'pods.power', 'pods.console', 'pods.files.read', 'pods.files.write', 'pods.terminal', 'pods.manage', 'pods.delete', 'endpoints.view', 'endpoints.manage', 'secrets.view', 'secrets.write', 'secrets.reveal']
const rank = (a: string) => (ORDER.indexOf(a) + 1 || ORDER.length + 1)

function PodPermissionPicker({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const catalog = useGrantCatalog()
  const defs = (catalog.data ?? []).filter((d) => d.kind === 'pod').sort((a, b) => rank(a.action) - rank(b.action))
  if (catalog.isPending) return <Skeleton height={80} />
  return (
    <div className="share-custom">
      {defs.map((d) => (
        <Checkbox
          key={d.action}
          checked={value.includes(d.action)}
          onChange={(on) => onChange(on ? [...value, d.action] : value.filter((a) => a !== d.action))}
          label={d.label}
          description={d.description}
        />
      ))}
    </div>
  )
}

function InviteSection({ pod, grants, disabled }: { pod: Pod; grants: Grant[]; disabled: boolean }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [note, setNote] = useState(`Access to ${pod.name}`)
  const [hours, setHours] = useState('72')
  const [url, setUrl] = useState<string | null>(null)
  const create = useMutation({
    mutationFn: () =>
      api<{ url: string; path: string }>('/invites', { method: 'POST', body: { note: note.trim(), expiresInHours: Number(hours), grants } }),
    onSuccess: (r) => {
      setUrl(r.url || `${location.origin}${r.path}`)
      qc.invalidateQueries({ queryKey: qk.invites })
    },
    onError: (e) => toast.error(e, 'Could not create the invite'),
  })

  if (url)
    return (
      <div className="stack" style={{ ['--gap' as string]: '10px' }}>
        <span className="field__label">Send this link to them</span>
        <CopyField value={url} wrap large label="Copy link" />
        <div className="row row--between">
          <span className="muted" style={{ fontSize: 13 }}>
            Works once. They choose a username and password, and this pod is waiting for them.
          </span>
          <Button size="sm" variant="ghost" onClick={() => setUrl(null)}>
            Create another
          </Button>
        </div>
      </div>
    )

  return (
    <div className="stack">
      <div className="form-grid">
        <Field label="Note" optional hint="Only you see this, on the Invites page.">
          <Input value={note} onChange={(e) => setNote(e.target.value)} />
        </Field>
        <div className="field">
          <span className="field__label">Link expires after</span>
          <Segmented
            label="Expiry"
            value={hours}
            onChange={setHours}
            options={[
              { key: '24', label: '1 day' },
              { key: '72', label: '3 days' },
              { key: '168', label: '7 days' },
            ]}
          />
        </div>
      </div>
      <div>
        <Button variant="primary" icon={IconLink} loading={create.isPending} disabled={disabled} onClick={() => create.mutate()}>
          Create invite link
        </Button>
      </div>
    </div>
  )
}

/** Direct grants on exactly this pod are replaced; everything else is kept. */
function mergeGrants(existing: Grant[], res: string, next: Grant[]): Grant[] {
  return [...existing.filter((g) => g.resource !== res), ...next]
}

function UserSection({ pod, grants, disabled }: { pod: Pod; grants: Grant[]; disabled: boolean }) {
  const { me } = useSession()
  const users = useUsers()
  const qc = useQueryClient()
  const toast = useToast()
  const [userId, setUserId] = useState('')
  const res = `pod:${pod.name}`
  const choices = (users.data ?? []).filter((u) => !u.owner && !u.disabled && u.id !== me?.user.id)
  const user = choices.find((u) => u.id === userId)
  const hadPod = user?.grants.some((g) => g.resource === res)

  const give = useMutation({
    mutationFn: () => api(`/users/${encodeURIComponent(userId)}`, { method: 'PATCH', body: { grants: mergeGrants(user!.grants, res, grants) } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: qk.users })
      qc.invalidateQueries({ queryKey: qk.user(userId) })
      toast.success(hadPod ? 'Access updated' : 'Access given', `${displayName(user!)} can now use ${pod.name}.`)
      setUserId('')
    },
    onError: (e) => toast.error(e, 'Could not give access'),
  })

  if (users.isPending) return <Skeleton height={40} />
  if (!choices.length)
    return <p className="muted" style={{ fontSize: 13 }}>There are no other users yet. Send an invite link instead.</p>
  return (
    <div className="share-user">
      <Field label="User" hint={hadPod ? 'They already have access to this pod; this replaces it.' : undefined}>
        <Select value={userId} onChange={(e) => setUserId(e.target.value)}>
          <option value="">Choose a user…</option>
          {choices.map((u) => (
            <option key={u.id} value={u.id}>
              {displayName(u)} ({u.username})
            </option>
          ))}
        </Select>
      </Field>
      <Button variant="primary" icon={IconUserAdd} disabled={!userId || disabled} loading={give.isPending} onClick={() => give.mutate()}>
        {hadPod ? 'Update access' : 'Give access'}
      </Button>
    </div>
  )
}

interface Holder {
  user: UserView
  direct: Grant[]
  viaRoles: Role[]
  allPods: boolean
  all: Grant[]
}

function PeopleWithAccess({ pod, canEdit }: { pod: Pod; canEdit: boolean }) {
  const users = useUsers()
  const roles = useRoles()
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const res = `pod:${pod.name}`

  const holders = useMemo<Holder[]>(() => {
    const rs = roles.data ?? []
    return (users.data ?? [])
      .filter((u) => !u.owner)
      .map((u) => {
        const viaRoles = rs.filter((r) => u.roles.includes(r.id) && podGrants(r.grants, res).length > 0)
        const direct = podGrants(u.grants, res)
        const all = [...direct, ...viaRoles.flatMap((r) => podGrants(r.grants, res))]
        return { user: u, direct, viaRoles, all, allPods: all.some((g) => g.resource !== res) }
      })
      .filter((h) => h.all.length > 0 && makeAuthz(false, h.all).can('pods.view', res))
  }, [users.data, roles.data, res])

  const remove = (h: Holder) =>
    confirm({
      title: `Remove ${displayName(h.user)}’s access?`,
      description: h.allPods || h.viaRoles.length
        ? 'This removes the permissions given for this pod only. Access through roles or to all pods stays; change that on their user page.'
        : `They can no longer see or use ${pod.name}.`,
      confirmLabel: 'Remove access',
      onConfirm: async () => {
        await api(`/users/${encodeURIComponent(h.user.id)}`, { method: 'PATCH', body: { grants: h.user.grants.filter((g) => g.resource !== res) } })
        await qc.invalidateQueries({ queryKey: qk.users })
        toast.success('Access removed', displayName(h.user))
      },
    })

  return (
    <div className="field">
      <span className="field__label">People with access</span>
      {users.isPending ? (
        <Skeleton height={44} />
      ) : holders.length === 0 ? (
        <p className="muted" style={{ fontSize: 13 }}>Only owners so far. Anyone you share with shows up here.</p>
      ) : (
        <ul className="list share-people">
          {holders.map((h) => (
            <li key={h.user.id}>
              <Avatar name={displayName(h.user)} />
              <Link to={`/users/${h.user.id}`} className="list__main list-link">
                <div className="list__title truncate">{displayName(h.user)}</div>
                <div className="list__meta">
                  {[
                    h.viaRoles.length ? `via ${h.viaRoles.map((r) => r.name).join(', ')}` : null,
                    h.allPods ? 'has access to all pods' : null,
                  ]
                    .filter(Boolean)
                    .join(', ') || `@${h.user.username}`}
                </div>
              </Link>
              <Badge>{describeAccess(h.all, res)}</Badge>
              {canEdit && h.user.grants.some((g) => g.resource === res) && (
                <Button size="sm" variant="ghost" onClick={() => remove(h)}>
                  Remove
                </Button>
              )}
            </li>
          ))}
        </ul>
      )}
      {confirmNode}
    </div>
  )
}
