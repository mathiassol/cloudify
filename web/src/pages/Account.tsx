import { useEffect, useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Avatar,
  Badge,
  Button,
  Callout,
  CodeInput,
  CopyField,
  Dialog,
  EmptyState,
  Field,
  GrantEditor,
  GrantList,
  Input,
  PageHeader,
  Panel,
  PasswordInput,
  Select,
  Skeleton,
  StatusDot,
  Tabs,
  Checkbox,
  useConfirm,
  useToast,
} from '../components'
import { IconAdd, IconCommand, IconDevices, IconInfo, IconKeySquare, IconPasskey, IconPhone, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { describeUserAgent, formatDate, formatDateTime, isPast, passwordError, pluralise, relativeTime } from '../lib/format'
import { qk, useRoles } from '../lib/queries'
import { displayName, useSession } from '../lib/session'
import type { Grant, Passkey, Session, Token } from '../lib/types'
import { PasskeyAdd, RecoveryCodes, TotpSetup } from '../features/security'
import { MyNotificationsPanel } from '../features/notify/NotificationsTab'
import { LinkedSignInsPanel } from '../features/SsoPanels'

type TabKey = 'profile' | 'security' | 'sessions' | 'tokens'

export function Account() {
  const [params, setParams] = useSearchParams()
  const raw = params.get('tab')
  const tab: TabKey = raw === 'security' || raw === 'sessions' || raw === 'tokens' ? raw : 'profile'
  return (
    <>
      <PageHeader title="Account" description="Your profile, how you sign in, and where you are signed in." />
      <Tabs<TabKey>
        label="Account sections"
        value={tab}
        onChange={(k) => setParams(k === 'profile' ? {} : { tab: k }, { replace: true })}
        items={[
          { key: 'profile', label: 'Profile' },
          { key: 'security', label: 'Sign-in & security' },
          { key: 'sessions', label: 'Devices' },
          { key: 'tokens', label: 'Access tokens' },
        ]}
      />
      <div className="tab-panel" role="tabpanel">
        {tab === 'profile' && <ProfileTab />}
        {tab === 'security' && <SecurityTab />}
        {tab === 'sessions' && <SessionsTab />}
        {tab === 'tokens' && <TokensTab />}
      </div>
    </>
  )
}

/* ---------------- Profile ---------------- */

function ProfileTab() {
  const { me, authz, refresh } = useSession()
  const roles = useRoles()
  const toast = useToast()
  const [name, setName] = useState(me?.user.displayName ?? '')
  const save = useMutation({
    mutationFn: () => api(`/users/${encodeURIComponent(me!.user.id)}`, { method: 'PATCH', body: { displayName: name.trim() } }),
    onSuccess: () => {
      void refresh()
      toast.success('Display name saved')
    },
    onError: (e) => toast.error(e, 'Could not save display name'),
  })
  if (!me) return null
  const u = me.user
  const canEdit = authz.can('users.manage')
  const roleNames = u.roles.map((id) => roles.data?.find((r) => r.id === id)?.name ?? id)

  return (
    <div className="stack" style={{ ['--gap' as string]: '20px' }}>
      <Panel
        title="Profile"
        footer={
          canEdit && (
            <Button variant="primary" disabled={name.trim() === (u.displayName ?? '')} loading={save.isPending} onClick={() => save.mutate()}>
              Save
            </Button>
          )
        }
      >
        <div className="profile-head">
          <Avatar name={displayName(u)} large />
          <div className="stack" style={{ ['--gap' as string]: '16px', flex: 1, minWidth: 0 }}>
            <Field label="Display name" hint={canEdit ? 'Shown to other people on this Cloudify.' : 'Ask the owner if you want this changed.'}>
              <Input value={name} onChange={(e) => setName(e.target.value)} disabled={!canEdit} placeholder={u.username} />
            </Field>
            <dl className="kv">
              <dt>Username</dt>
              <dd className="mono">{u.username}</dd>
              <dt>Role</dt>
              <dd>
                {u.owner ? (
                  <Badge tone="accent">Owner</Badge>
                ) : roleNames.length ? (
                  <span className="row" style={{ ['--gap' as string]: '4px' }}>
                    {roleNames.map((r) => (
                      <Badge key={r}>{r}</Badge>
                    ))}
                  </span>
                ) : (
                  <span className="muted">No roles</span>
                )}
              </dd>
              <dt>Member since</dt>
              <dd>{formatDate(u.createdAt)}</dd>
            </dl>
          </div>
        </div>
      </Panel>
      <Panel title="What you can do" description="Permissions from your roles and those given to you directly." flush>
        {u.owner ? (
          <div style={{ padding: '0 24px 16px' }}>
            <Callout icon={IconInfo}>As the owner, you can do everything.</Callout>
          </div>
        ) : (
          <div style={{ padding: me.grants.length ? 0 : '0 24px 16px' }}>
            <GrantList grants={me.grants} empty="Nothing yet. The owner can give you access to pods and tools." />
          </div>
        )}
      </Panel>
    </div>
  )
}

/* ---------------- Security ---------------- */

function SecurityTab() {
  return (
    <div className="stack" style={{ ['--gap' as string]: '20px' }}>
      <AuthenticatorPanel />
      <PasskeysPanel />
      <RecoveryPanel />
      <PasswordPanel />
      <LinkedSignInsPanel />
      <MyNotificationsPanel />
    </div>
  )
}

function PasswordPanel() {
  const toast = useToast()
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [repeat, setRepeat] = useState('')
  const [submitted, setSubmitted] = useState(false)
  const m = useMutation({
    mutationFn: () => api('/auth/password', { method: 'POST', body: { current, new: next } }),
    onSuccess: () => {
      toast.success('Password changed', 'Your other sessions were signed out.')
      setCurrent('')
      setNext('')
      setRepeat('')
      setSubmitted(false)
    },
    onError: (e) => toast.error(e, 'Could not change password'),
  })
  const errs = { next: passwordError(next), repeat: repeat !== next ? 'The passwords do not match.' : null }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setSubmitted(true)
    if (current && !errs.next && !errs.repeat) m.mutate()
  }
  return (
    <form onSubmit={submit}>
      <Panel
        title="Password"
        description="Changing it signs you out everywhere else."
        footer={
          <Button type="submit" variant="primary" loading={m.isPending} disabled={!current || !next}>
            Change password
          </Button>
        }
      >
        <div className="form-grid form-grid--3">
          <Field label="Current password" error={submitted && !current ? 'Enter your current password.' : null}>
            <PasswordInput autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} />
          </Field>
          <Field label="New password" hint="At least 10 characters." error={submitted || next ? (next ? errs.next : null) : null}>
            <PasswordInput autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} />
          </Field>
          <Field label="Repeat new password" error={submitted || repeat ? errs.repeat : null}>
            <PasswordInput autoComplete="new-password" value={repeat} onChange={(e) => setRepeat(e.target.value)} />
          </Field>
        </div>
      </Panel>
    </form>
  )
}

function AuthenticatorPanel() {
  const { me, refresh } = useSession()
  const toast = useToast()
  const [mode, setMode] = useState<'idle' | 'setup'>('idle')
  const [codes, setCodes] = useState<string[] | null>(null)
  const [disableOpen, setDisableOpen] = useState(false)
  if (!me) return null
  const on = me.user.totp

  return (
    <Panel
      title="Authenticator app"
      description="A 6-digit code from an app on your phone, asked for at sign-in."
      actions={
        on ? (
          <StatusDot tone="success" label="On" />
        ) : mode === 'idle' ? (
          <Button size="sm" variant="primary" icon={IconPhone} onClick={() => setMode('setup')}>
            Set up
          </Button>
        ) : undefined
      }
    >
      {on ? (
        <div className="row row--between">
          <span className="muted">Codes from your authenticator app are accepted at sign-in.</span>
          <Button size="sm" variant="danger" onClick={() => setDisableOpen(true)}>
            Turn off
          </Button>
        </div>
      ) : mode === 'setup' ? (
        <TotpSetup
          onCancel={() => setMode('idle')}
          onDone={(c) => {
            setCodes(c)
            setMode('idle')
            void refresh()
            toast.success('Authenticator app turned on')
          }}
        />
      ) : (
        <span className="muted">Not set up. Recommended: it also gives you recovery codes.</span>
      )}
      <Dialog
        open={!!codes}
        onClose={() => setCodes(null)}
        dismissible={false}
        title="Save your recovery codes"
        description="If you lose your phone, each code lets you sign in once. They are shown only now."
      >
        {codes && <RecoveryCodes codes={codes} onContinue={() => setCodes(null)} continueLabel="Done" />}
      </Dialog>
      <DisableTotpDialog open={disableOpen} onClose={() => setDisableOpen(false)} />
    </Panel>
  )
}

function DisableTotpDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { refresh } = useSession()
  const toast = useToast()
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const m = useMutation({
    mutationFn: () => api('/auth/totp/disable', { method: 'POST', body: { password, code } }),
    onSuccess: () => {
      void refresh()
      toast.success('Authenticator app turned off')
      setPassword('')
      setCode('')
      onClose()
    },
    onError: (e) => {
      setError(errorMessage(e))
      setCode('')
    },
  })
  useEffect(() => {
    if (open) setError(null)
  }, [open])
  return (
    <Dialog
      open={open}
      onClose={() => !m.isPending && onClose()}
      title="Turn off authenticator app?"
      description="Your recovery codes stop working too. Confirm with your password and a current code."
      onSubmit={() => m.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={m.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="danger" loading={m.isPending} disabled={!password || code.length !== 6}>
            Turn off
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label="Password">
          <PasswordInput autoFocus autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        <div className="field">
          <span className="field__label">Code from your app</span>
          <CodeInput value={code} onChange={setCode} autoFocus={false} error={!!error} />
        </div>
        {error && <Callout tone="danger">{error}</Callout>}
      </div>
    </Dialog>
  )
}

function PasskeysPanel() {
  const { refresh } = useSession()
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [adding, setAdding] = useState(false)
  const q = useQuery({ queryKey: qk.passkeys, queryFn: () => api<{ passkeys: Passkey[] }>('/auth/passkeys').then((r) => r.passkeys ?? []) })

  return (
    <Panel
      title="Passkeys"
      description="Sign in with your fingerprint, face, device PIN or a security key. Works as a second step or on its own."
      actions={
        <Button size="sm" icon={IconAdd} onClick={() => setAdding(true)}>
          Add passkey
        </Button>
      }
      flush
    >
      {q.isPending ? (
        <div style={{ padding: '8px 24px 16px' }}>
          <Skeleton height={36} />
        </div>
      ) : (q.data ?? []).length === 0 ? (
        <EmptyState compact icon={IconPasskey} title="No passkeys yet" />
      ) : (
        <ul className="list">
          {q.data!.map((p) => (
            <li key={p.id}>
              <span className="list__icon">
                <IconPasskey size={20} />
              </span>
              <div className="list__main">
                <div className="list__title truncate">{p.name}</div>
                <div className="list__meta">
                  Added {formatDate(p.createdAt)}, {p.lastUsedAt ? `last used ${relativeTime(p.lastUsedAt).toLowerCase()}` : 'not used yet'}
                </div>
              </div>
              <Button
                size="sm"
                variant="ghost"
                onClick={() =>
                  confirm({
                    title: `Remove ${p.name}?`,
                    description: 'You can no longer sign in with it. Remove it from the device too if you no longer need it.',
                    confirmLabel: 'Remove',
                    onConfirm: async () => {
                      await api(`/auth/passkeys/${encodeURIComponent(p.id)}`, { method: 'DELETE' })
                      qc.invalidateQueries({ queryKey: qk.passkeys })
                      void refresh()
                      toast.success('Passkey removed')
                    },
                  })
                }
              >
                Remove
              </Button>
            </li>
          ))}
        </ul>
      )}
      <Dialog open={adding} onClose={() => setAdding(false)} title="Add a passkey" description="Your browser will ask you to confirm with your fingerprint, face, PIN or a security key.">
        <PasskeyAdd
          onCancel={() => setAdding(false)}
          onDone={() => {
            setAdding(false)
            qc.invalidateQueries({ queryKey: qk.passkeys })
            void refresh()
            toast.success('Passkey added')
          }}
        />
      </Dialog>
      {confirmNode}
    </Panel>
  )
}

function RecoveryPanel() {
  const { me, refresh } = useSession()
  const [open, setOpen] = useState(false)
  const [password, setPassword] = useState('')
  const [codes, setCodes] = useState<string[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const m = useMutation({
    mutationFn: () => api<{ recoveryCodes: string[] }>('/auth/recovery/regenerate', { method: 'POST', body: { password } }),
    onSuccess: (r) => {
      setCodes(r.recoveryCodes)
      setPassword('')
      void refresh()
    },
    onError: (e) => setError(errorMessage(e)),
  })
  if (!me || !me.user.totp) return null
  const left = me.recoveryCodesLeft
  const close = () => {
    setOpen(false)
    setCodes(null)
    setError(null)
    setPassword('')
  }
  return (
    <Panel
      title="Recovery codes"
      description="One-time codes for when you can't use your authenticator app."
      actions={<StatusDot tone={left <= 3 ? 'warning' : 'success'} label={`${pluralise(left, 'code')} left`} />}
    >
      <div className="row row--between">
        <span className="muted">{left <= 3 ? 'You are running low. Generate a new set and store it safely.' : 'Generating a new set replaces the old codes.'}</span>
        <Button size="sm" onClick={() => setOpen(true)}>
          Generate new codes
        </Button>
      </div>
      <Dialog
        open={open}
        onClose={close}
        dismissible={!m.isPending && !codes}
        title={codes ? 'Your new recovery codes' : 'Generate new recovery codes?'}
        description={codes ? 'Your old codes no longer work. These are shown only now.' : 'Your current codes stop working. Confirm with your password.'}
        onSubmit={codes ? undefined : () => m.mutate()}
        footer={
          !codes && (
            <>
              <Button variant="ghost" onClick={close} disabled={m.isPending}>
                Cancel
              </Button>
              <Button type="submit" variant="primary" loading={m.isPending} disabled={!password}>
                Generate
              </Button>
            </>
          )
        }
      >
        {codes ? (
          <RecoveryCodes codes={codes} onContinue={close} continueLabel="Done" />
        ) : (
          <div className="stack">
            <Field label="Password" error={error}>
              <PasswordInput autoFocus autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
            </Field>
          </div>
        )}
      </Dialog>
    </Panel>
  )
}

/* ---------------- Sessions ---------------- */

const METHOD_LABEL: Record<string, string> = {
  password: 'Password',
  'password+totp': 'Password and code',
  'password+passkey': 'Password and passkey',
  'password+recovery': 'Password and recovery code',
  passkey: 'Passkey',
  invite: 'Invite link',
}

function SessionsTab() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const q = useQuery({ queryKey: qk.sessions, queryFn: () => api<{ sessions: Session[] }>('/auth/sessions').then((r) => r.sessions ?? []) })
  const others = (q.data ?? []).filter((s) => !s.current)

  const revoke = async (ids: string[]) => {
    for (const id of ids) await api(`/auth/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
    qc.invalidateQueries({ queryKey: qk.sessions })
  }

  return (
    <Panel
      title="Signed-in devices"
      description="Browsers where your account is signed in. Sign out anything you don't recognise."
      actions={
        others.length > 0 && (
          <Button
            size="sm"
            onClick={() =>
              confirm({
                title: 'Sign out all other devices?',
                description: `${pluralise(others.length, 'session')} will be signed out. This browser stays signed in.`,
                confirmLabel: 'Sign out others',
                onConfirm: async () => {
                  await revoke(others.map((s) => s.id))
                  toast.success('Other devices signed out')
                },
              })
            }
          >
            Sign out others
          </Button>
        )
      }
      flush
    >
      {q.isPending ? (
        <div style={{ padding: '8px 24px 16px' }}>
          <Skeleton height={36} />
        </div>
      ) : (
        <ul className="list">
          {(q.data ?? []).map((s) => (
            <li key={s.id}>
              <span className="list__icon">
                <IconDevices size={20} />
              </span>
              <div className="list__main">
                <div className="list__title">
                  {describeUserAgent(s.userAgent)} {s.current && <Badge tone="accent">This device</Badge>}
                </div>
                <div className="list__meta">
                  <span className="mono">{s.ip || 'Unknown IP'}</span>, {METHOD_LABEL[s.method ?? ''] ?? s.method}, active {relativeTime(s.lastSeenAt).toLowerCase()}
                </div>
              </div>
              {!s.current && (
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    confirm({
                      title: 'Sign out this device?',
                      description: `${describeUserAgent(s.userAgent)}, signed in ${formatDateTime(s.createdAt)}.`,
                      confirmLabel: 'Sign out',
                      onConfirm: async () => {
                        await revoke([s.id])
                        toast.success('Device signed out')
                      },
                    })
                  }
                >
                  Sign out
                </Button>
              )}
            </li>
          ))}
        </ul>
      )}
      {confirmNode}
    </Panel>
  )
}

/* ---------------- Tokens ---------------- */

function TokensTab() {
  const { me } = useSession()
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<string | null>(null)
  const q = useQuery({ queryKey: qk.tokens, queryFn: () => api<{ tokens: Token[] }>('/tokens').then((r) => r.tokens ?? []) })

  return (
    <div className="stack" style={{ ['--gap' as string]: '20px' }}>
      <Panel
        title="Access tokens"
        description="Tokens let the Cloudify CLI and scripts act as you. Running cloudify login creates one automatically after you approve it."
        actions={
          !me?.viaToken && (
            <Button size="sm" icon={IconAdd} onClick={() => setCreating(true)}>
              Create token
            </Button>
          )
        }
        flush
      >
        {q.isPending ? (
          <div style={{ padding: '8px 24px 16px' }}>
            <Skeleton height={36} />
          </div>
        ) : (q.data ?? []).length === 0 ? (
          <EmptyState compact icon={IconKeySquare} title="No access tokens" description="Run cloudify login in a terminal, or create a token for a script." />
        ) : (
          <ul className="list">
            {q.data!.map((t) => {
              const expired = isPast(t.expiresAt)
              return (
                <li key={t.id}>
                  <span className="list__icon">
                    <IconCommand size={20} />
                  </span>
                  <div className="list__main">
                    <div className="list__title truncate">
                      {t.name} {t.grants?.length ? <Badge>Limited</Badge> : null} {expired && <Badge tone="danger">Expired</Badge>}
                    </div>
                    <div className="list__meta">
                      Created {formatDate(t.createdAt)}, {t.expiresAt ? (expired ? `expired ${formatDate(t.expiresAt)}` : `expires ${formatDate(t.expiresAt)}`) : 'never expires'},{' '}
                      {t.lastUsedAt ? `last used ${relativeTime(t.lastUsedAt).toLowerCase()}` : 'never used'}
                    </div>
                  </div>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() =>
                      confirm({
                        title: `Revoke ${t.name}?`,
                        description: 'Anything using this token loses access immediately.',
                        confirmLabel: 'Revoke',
                        onConfirm: async () => {
                          await api(`/tokens/${encodeURIComponent(t.id)}`, { method: 'DELETE' })
                          qc.invalidateQueries({ queryKey: qk.tokens })
                          toast.success('Token revoked')
                        },
                      })
                    }
                  >
                    Revoke
                  </Button>
                </li>
              )
            })}
          </ul>
        )}
      </Panel>
      <CreateTokenDialog
        open={creating}
        onClose={() => setCreating(false)}
        onCreated={(tok) => {
          setCreating(false)
          setCreated(tok)
        }}
      />
      <Dialog
        open={!!created}
        onClose={() => setCreated(null)}
        title="Token created"
        description="Copy it now. It is shown only once."
        footer={
          <Button variant="primary" onClick={() => setCreated(null)}>
            Done
          </Button>
        }
      >
        {created && (
          <div className="stack">
            <CopyField value={created} wrap large label="Copy token" />
            <p className="field__hint">
              Send it as <code>Authorization: Bearer &lt;token&gt;</code>, or give it to the CLI. Treat it like a password.
            </p>
          </div>
        )}
      </Dialog>
      {confirmNode}
    </div>
  )
}

const TOKEN_EXPIRY = [
  { days: 7, label: '7 days' },
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 365, label: '1 year' },
  { days: 0, label: 'Never' },
]

function CreateTokenDialog({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: (token: string) => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState('')
  const [days, setDays] = useState(30)
  const [limit, setLimit] = useState(false)
  const [grants, setGrants] = useState<Grant[]>([])
  const [submitted, setSubmitted] = useState(false)
  const m = useMutation({
    mutationFn: () =>
      api<{ token: string; id: string }>('/tokens', {
        method: 'POST',
        body: { name: name.trim(), expiresInDays: days, ...(limit && grants.length ? { grants } : {}) },
      }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: qk.tokens })
      onCreated(r.token)
      setName('')
      setGrants([])
      setLimit(false)
      setSubmitted(false)
    },
    onError: (e) => toast.error(e, 'Could not create token'),
  })
  return (
    <Dialog
      open={open}
      onClose={() => !m.isPending && onClose()}
      title="Create access token"
      wide
      onSubmit={() => {
        setSubmitted(true)
        if (name.trim() && !(limit && grants.length === 0)) m.mutate()
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={m.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={m.isPending}>
            Create token
          </Button>
        </>
      }
    >
      <div className="stack">
        <div className="form-grid">
          <Field label="Name" hint="Where it will be used, for example backup script." error={submitted && !name.trim() ? 'Give the token a name.' : null}>
            <Input autoFocus maxLength={80} value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Field label="Expires after">
            <Select value={days} onChange={(e) => setDays(Number(e.target.value))}>
              {TOKEN_EXPIRY.map((x) => (
                <option key={x.days} value={x.days}>
                  {x.label}
                </option>
              ))}
            </Select>
          </Field>
        </div>
        <Checkbox
          checked={limit}
          onChange={setLimit}
          label="Limit what this token can do"
          description="Without limits the token can do everything you can."
        />
        {limit && (
          <>
            {submitted && grants.length === 0 && (
              <Callout tone="warning" icon={IconWarning}>
                Pick at least one permission, or turn off the limit.
              </Callout>
            )}
            <GrantEditor value={grants} onChange={setGrants} />
          </>
        )}
      </div>
    </Dialog>
  )
}
