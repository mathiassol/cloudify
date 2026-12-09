import { useState, type FormEvent } from 'react'
import { Navigate, useSearchParams } from 'react-router'
import { Button, Callout, CodeInput, Field, Input, PasswordInput } from '../components'
import { IconDanger, IconPasskey, IconPhone, IconRecovery } from '../icons'
import { api, ApiError, errorMessage } from '../lib/api'
import { useSession } from '../lib/session'
import type { LoginResponse, MfaMethod } from '../lib/types'
import { passkeyErrorMessage, passkeyLogin, passkeyMfa, passkeysSupported } from '../lib/webauthn'
import { AuthHeading, AuthLayout } from '../layout/AuthLayout'
import { Splash, safeNext } from '../layout/guards'
import { SsoButtons } from '../features/SsoPanels'

type Step = { kind: 'password' } | { kind: 'mfa'; ticket: string; methods: MfaMethod[]; method: MfaMethod }

export function Login() {
  const { me, loading, refresh } = useSession()
  const [params] = useSearchParams()
  const next = safeNext(params.get('next'))
  const [step, setStep] = useState<Step>({ kind: 'password' })
  const [notice, setNotice] = useState<string | null>(null)

  if (loading) return <Splash />
  if (me) return <Navigate to={me.mustEnroll2fa ? `/secure?next=${encodeURIComponent(next)}` : next} replace />

  const handle = async (res: LoginResponse) => {
    if (res.status === 'mfa' && res.ticket) {
      const methods = res.methods ?? []
      const method: MfaMethod = methods.includes('totp') ? 'totp' : methods.includes('passkey') ? 'passkey' : 'recovery'
      setNotice(null)
      setStep({ kind: 'mfa', ticket: res.ticket, methods, method })
      return
    }
    // Session cookie is set; loading /auth/me flips the page into the redirect above.
    await refresh()
  }

  const expired = () => {
    setStep({ kind: 'password' })
    setNotice('That sign-in took too long. Enter your password again.')
  }

  return (
    <AuthLayout>
      {step.kind === 'password' ? (
        <PasswordStep onResult={handle} notice={notice} next={next} />
      ) : (
        <MfaStep
          step={step}
          onMethod={(method) => setStep({ ...step, method })}
          onResult={handle}
          onExpired={expired}
          onBack={() => {
            setNotice(null)
            setStep({ kind: 'password' })
          }}
        />
      )}
    </AuthLayout>
  )
}

function PasswordStep({ onResult, notice, next }: { onResult: (r: LoginResponse) => Promise<void>; notice: string | null; next: string }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState<'password' | 'passkey' | null>(null)
  const [error, setError] = useState<string | null>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!username || !password) {
      setError('Enter your username and password.')
      return
    }
    setBusy('password')
    setError(null)
    try {
      const res = await api<LoginResponse>('/auth/login', { method: 'POST', body: { username: username.trim(), password }, quiet: true })
      await onResult(res)
    } catch (err) {
      setError(err instanceof ApiError && err.code === 'invalid_credentials' ? 'Wrong username or password.' : errorMessage(err))
      setBusy(null)
    }
  }

  const withPasskey = async () => {
    setBusy('passkey')
    setError(null)
    try {
      await onResult(await passkeyLogin())
    } catch (err) {
      setError(passkeyErrorMessage(err))
      setBusy(null)
    }
  }

  return (
    <>
      <AuthHeading title="Sign in" description="Welcome back. Sign in to manage your servers." />
      <form className="stack" onSubmit={submit} noValidate>
        {notice && <Callout tone="warning">{notice}</Callout>}
        <Field label="Username">
          <Input
            name="username"
            autoComplete="username webauthn"
            autoCapitalize="off"
            spellCheck={false}
            autoFocus
            value={username}
            onChange={(e) => setUsername(e.target.value.toLowerCase())}
          />
        </Field>
        <Field label="Password">
          <PasswordInput name="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        {error && (
          <Callout tone="danger" icon={IconDanger}>
            {error}
          </Callout>
        )}
        <Button type="submit" variant="primary" block loading={busy === 'password'} disabled={busy === 'passkey'}>
          Sign in
        </Button>
        {passkeysSupported() && (
          <>
            <div className="divider">or</div>
            <Button block icon={IconPasskey} onClick={withPasskey} loading={busy === 'passkey'} disabled={busy === 'password'}>
              Sign in with a passkey
            </Button>
          </>
        )}
        <SsoButtons next={next} />
      </form>
      <p className="auth__foot muted">No account? Ask the owner of this Cloudify for an invite link.</p>
    </>
  )
}

const METHOD_COPY: Record<MfaMethod, { title: string; description: string }> = {
  totp: { title: 'Enter your code', description: 'Open your authenticator app and enter the 6-digit code for Cloudify.' },
  passkey: { title: 'Confirm with your passkey', description: 'Use the passkey on this device or your security key to finish signing in.' },
  recovery: { title: 'Use a recovery code', description: 'Enter one of the recovery codes you saved when you set up two-step verification. Each code works once.' },
}

function MfaStep({
  step,
  onMethod,
  onResult,
  onExpired,
  onBack,
}: {
  step: Extract<Step, { kind: 'mfa' }>
  onMethod: (m: MfaMethod) => void
  onResult: (r: LoginResponse) => Promise<void>
  onExpired: () => void
  onBack: () => void
}) {
  const [code, setCode] = useState('')
  const [recovery, setRecovery] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const fail = (err: unknown) => {
    if (err instanceof ApiError && err.code === 'ticket_expired') return onExpired()
    setError(errorMessage(err))
    setBusy(false)
  }

  const submitCode = async (method: 'totp' | 'recovery', value: string) => {
    setBusy(true)
    setError(null)
    try {
      await onResult(await api<LoginResponse>('/auth/login/mfa', { method: 'POST', body: { ticket: step.ticket, method, code: value }, quiet: true }))
    } catch (err) {
      if (method === 'totp') setCode('')
      fail(err)
    }
  }

  const usePasskey = async () => {
    setBusy(true)
    setError(null)
    try {
      await onResult(await passkeyMfa(step.ticket))
    } catch (err) {
      if (err instanceof ApiError) return fail(err)
      setError(passkeyErrorMessage(err))
      setBusy(false)
    }
  }

  const switchTo = (m: MfaMethod) => {
    setError(null)
    setCode('')
    onMethod(m)
  }

  const copy = METHOD_COPY[step.method]
  const alternatives = step.methods.filter((m) => m !== step.method)

  return (
    <>
      <AuthHeading title={copy.title} description={copy.description} />
      <div className="stack" style={{ ['--gap' as string]: '20px' }}>
        {step.method === 'totp' && (
          <form
            className="stack"
            onSubmit={(e) => {
              e.preventDefault()
              if (code.length === 6) void submitCode('totp', code)
            }}
          >
            <CodeInput value={code} onChange={setCode} onComplete={(v) => submitCode('totp', v)} error={!!error} disabled={busy} />
            {error && <div className="field__error">{error}</div>}
            <Button type="submit" variant="primary" block loading={busy} disabled={code.length !== 6}>
              Verify
            </Button>
          </form>
        )}

        {step.method === 'passkey' && (
          <div className="stack">
            {error && <Callout tone="danger">{error}</Callout>}
            <Button variant="primary" block icon={IconPasskey} onClick={usePasskey} loading={busy} autoFocus>
              Use passkey
            </Button>
          </div>
        )}

        {step.method === 'recovery' && (
          <form
            className="stack"
            onSubmit={(e) => {
              e.preventDefault()
              if (recovery.trim()) void submitCode('recovery', recovery.trim())
            }}
          >
            <Field label="Recovery code" error={error}>
              <Input mono autoFocus autoComplete="off" spellCheck={false} placeholder="xxxx-xxxx" value={recovery} onChange={(e) => setRecovery(e.target.value)} />
            </Field>
            <Button type="submit" variant="primary" block loading={busy} disabled={!recovery.trim()}>
              Verify
            </Button>
          </form>
        )}

        {alternatives.length > 0 && (
          <div className="mfa-alts">
            <div className="divider">Other ways to verify</div>
            {alternatives.map((m) => (
              <button key={m} type="button" className="mfa-alt" onClick={() => switchTo(m)} disabled={busy}>
                {m === 'totp' && <IconPhone size={20} />}
                {m === 'passkey' && <IconPasskey size={20} />}
                {m === 'recovery' && <IconRecovery size={20} />}
                <span>{m === 'totp' ? 'Authenticator app code' : m === 'passkey' ? 'Passkey or security key' : 'Recovery code'}</span>
              </button>
            ))}
          </div>
        )}
        <div>
          <button type="button" className="link-btn" onClick={onBack}>
            Back to sign in
          </button>
        </div>
      </div>
    </>
  )
}
