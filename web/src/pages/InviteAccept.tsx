import { useState, type FormEvent } from 'react'
import { Link, Navigate, useParams } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { Button, Callout, EmptyState, Field, Input, PasswordInput, SkeletonText } from '../components'
import { IconDanger, IconInvites, IconShield } from '../icons'
import { api, ApiError, errorMessage } from '../lib/api'
import { formatDateTime, passwordError, usernameError } from '../lib/format'
import { useSession } from '../lib/session'
import type { InviteInfo, LoginResponse } from '../lib/types'
import { AuthHeading, AuthLayout } from '../layout/AuthLayout'

export function InviteAccept() {
  const { token = '' } = useParams()
  const { me, refresh } = useSession()
  const info = useQuery({
    queryKey: ['invite', token],
    queryFn: () => api<InviteInfo>(`/invites/accept/${encodeURIComponent(token)}`, { quiet: true }),
    retry: false,
  })
  const [accepted, setAccepted] = useState(false)

  if (accepted && me) return <Navigate to={me.mustEnroll2fa ? '/secure' : '/'} replace />

  return (
    <AuthLayout>
      {info.isPending ? (
        <SkeletonText lines={5} />
      ) : info.isError ? (
        <EmptyState
          icon={IconInvites}
          title="This invite link can't be used"
          description={
            info.error instanceof ApiError && info.error.status === 410
              ? 'It has already been used, was revoked, or has expired. Ask the person who invited you for a new link.'
              : errorMessage(info.error)
          }
          actions={
            <Link to="/login" className="btn">
              <span className="btn__label">Go to sign in</span>
            </Link>
          }
        />
      ) : (
        <AcceptForm
          token={token}
          info={info.data}
          signedInAs={me?.user.username}
          onAccepted={async () => {
            await refresh()
            setAccepted(true)
          }}
        />
      )}
    </AuthLayout>
  )
}

function AcceptForm({ token, info, signedInAs, onAccepted }: { token: string; info: InviteInfo; signedInAs?: string; onAccepted: () => Promise<void> }) {
  const [displayName, setDisplayName] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [touched, setTouched] = useState<Record<string, boolean>>({})
  const [submitted, setSubmitted] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const errs = {
    username: usernameError(username),
    password: passwordError(password),
    confirm: confirm !== password ? 'The passwords do not match.' : null,
  }
  const show = (k: keyof typeof errs) => (touched[k] || submitted ? errs[k] : null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setSubmitted(true)
    if (errs.username || errs.password || errs.confirm) return
    setBusy(true)
    setError(null)
    try {
      await api<LoginResponse>(`/invites/accept/${encodeURIComponent(token)}`, {
        method: 'POST',
        body: { username, password, displayName: displayName.trim() },
        quiet: true,
      })
      await onAccepted()
    } catch (err) {
      setError(errorMessage(err))
      setBusy(false)
    }
  }

  return (
    <>
      <AuthHeading
        title="Create your account"
        description={info.invitedBy ? `${info.invitedBy} invited you to their Cloudify.` : 'You have been invited to a Cloudify.'}
      />
      <form className="stack" onSubmit={submit} noValidate>
        {signedInAs && (
          <Callout tone="warning">
            You are signed in as <strong>{signedInAs}</strong>. Creating this account signs you in as the new user instead.
          </Callout>
        )}
        <Field label="Your name" optional hint="Shown to other people on this Cloudify.">
          <Input autoComplete="name" value={displayName} onChange={(e) => setDisplayName(e.target.value)} autoFocus />
        </Field>
        <Field label="Username" error={show('username')} hint="Lowercase letters, digits, '.', '_' or '-'. You sign in with this.">
          <Input
            autoComplete="username"
            autoCapitalize="off"
            spellCheck={false}
            value={username}
            onChange={(e) => setUsername(e.target.value.toLowerCase().replace(/\s/g, ''))}
            onBlur={() => setTouched((t) => ({ ...t, username: true }))}
          />
        </Field>
        <Field label="Password" error={show('password')} hint="At least 10 characters. A short sentence works well.">
          <PasswordInput
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            onBlur={() => setTouched((t) => ({ ...t, password: true }))}
          />
        </Field>
        <Field label="Repeat password" error={show('confirm')}>
          <PasswordInput
            autoComplete="new-password"
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
            onBlur={() => setTouched((t) => ({ ...t, confirm: true }))}
          />
        </Field>
        {info.require2fa && (
          <Callout icon={IconShield}>After you create your account, you'll set up two-step verification.</Callout>
        )}
        {error && (
          <Callout tone="danger" icon={IconDanger}>
            {error}
          </Callout>
        )}
        <Button type="submit" variant="primary" block loading={busy}>
          Create account
        </Button>
        <p className="field__hint">This invite link works once and expires {formatDateTime(info.expiresAt)}.</p>
      </form>
    </>
  )
}
