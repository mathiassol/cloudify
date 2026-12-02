import { useState, type FormEvent } from 'react'
import { Link, useSearchParams } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { Button, Callout, EmptyState, Field, Input, Panel, SkeletonText, useToast } from '../components'
import { IconCheck, IconClose, IconCommand, IconWarning } from '../icons'
import { api, ApiError, errorMessage } from '../lib/api'
import { relativeTime } from '../lib/format'
import { displayName, useSession } from '../lib/session'
import type { DeviceInfo } from '../lib/types'
import { AuthHeading, AuthLayout } from '../layout/AuthLayout'

/** CLI device login approval: /device?code=XXXX-XXXX */
export function Device() {
  const [params, setParams] = useSearchParams()
  const code = (params.get('code') ?? '').toUpperCase()
  return <AuthLayout>{code ? <Approve code={code} /> : <EnterCode onCode={(c) => setParams({ code: c })} />}</AuthLayout>
}

function EnterCode({ onCode }: { onCode: (c: string) => void }) {
  const [value, setValue] = useState('')
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const v = value.trim().toUpperCase()
    if (v) onCode(v.length === 8 && !v.includes('-') ? `${v.slice(0, 4)}-${v.slice(4)}` : v)
  }
  return (
    <>
      <AuthHeading title="Connect the Cloudify CLI" description="Enter the code shown in your terminal after running cloudify login." />
      <form className="stack" onSubmit={submit}>
        <Field label="Code">
          <Input mono autoFocus placeholder="XXXX-XXXX" value={value} onChange={(e) => setValue(e.target.value)} autoComplete="off" spellCheck={false} />
        </Field>
        <Button type="submit" variant="primary" block disabled={!value.trim()}>
          Continue
        </Button>
      </form>
    </>
  )
}

function Approve({ code }: { code: string }) {
  const { me } = useSession()
  const toast = useToast()
  const [result, setResult] = useState<'approved' | 'denied' | null>(null)
  const [busy, setBusy] = useState<'approve' | 'deny' | null>(null)
  const info = useQuery({
    queryKey: ['device', code],
    queryFn: () => api<DeviceInfo>(`/auth/device/${encodeURIComponent(code)}`),
    retry: false,
    enabled: result === null,
  })

  const act = async (kind: 'approve' | 'deny') => {
    setBusy(kind)
    try {
      await api(`/auth/device/${encodeURIComponent(code)}/${kind}`, { method: 'POST' })
      setResult(kind === 'approve' ? 'approved' : 'denied')
    } catch (e) {
      toast.error(e)
      setBusy(null)
    }
  }

  if (result === 'approved')
    return (
      <EmptyState
        icon={IconCheck}
        title="CLI connected"
        description="You can close this tab and return to your terminal. The CLI now has its own access token, which you can revoke from your account."
        actions={
          <Link to="/account?tab=tokens" className="btn">
            <span className="btn__label">View access tokens</span>
          </Link>
        }
      />
    )
  if (result === 'denied')
    return <EmptyState icon={IconClose} title="Sign-in denied" description="The CLI did not get access. You can close this tab." />

  if (info.isPending) return <SkeletonText lines={5} />
  if (info.isError)
    return (
      <EmptyState
        icon={IconWarning}
        title="No pending sign-in with this code"
        description={
          info.error instanceof ApiError && info.error.status === 404
            ? 'The code may have expired (they last 10 minutes) or was already used. Run cloudify login again.'
            : errorMessage(info.error)
        }
        actions={
          <Link to="/device" className="btn">
            <span className="btn__label">Enter another code</span>
          </Link>
        }
      />
    )

  const d = info.data
  return (
    <>
      <AuthHeading title="Approve CLI sign-in?" description="A command-line client is asking to act as you on this Cloudify." />
      <div className="stack">
        <Panel padded>
          <div className="device-card">
            <span className="list__icon">
              <IconCommand size={20} />
            </span>
            <dl className="kv">
              <dt>Client</dt>
              <dd>{d.clientName}</dd>
              <dt>Code</dt>
              <dd className="mono">{d.userCode}</dd>
              <dt>From</dt>
              <dd className="mono">{d.ip || 'Unknown'}</dd>
              <dt>Requested</dt>
              <dd>{relativeTime(d.createdAt)}</dd>
              <dt>Account</dt>
              <dd>{me ? displayName(me.user) : ''}</dd>
            </dl>
          </div>
        </Panel>
        <Callout icon={IconWarning} tone="warning">
          Only approve if you just ran <code>cloudify login</code> yourself and the code matches your terminal.
        </Callout>
        <div className="row">
          <Button variant="primary" onClick={() => act('approve')} loading={busy === 'approve'} disabled={!!busy}>
            Approve
          </Button>
          <Button onClick={() => act('deny')} loading={busy === 'deny'} disabled={!!busy}>
            Deny
          </Button>
        </div>
      </div>
    </>
  )
}
