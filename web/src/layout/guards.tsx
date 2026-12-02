import type { ReactNode } from 'react'
import { Navigate, useLocation } from 'react-router'
import { Button, EmptyState, LogoMark } from '../components'
import { IconLock, IconWarning } from '../icons'
import { errorMessage } from '../lib/api'
import { useSession } from '../lib/session'
import type { Authz } from '../lib/authz'

export function Splash() {
  return (
    <div className="splash" aria-busy aria-label="Loading">
      <LogoMark size={32} />
    </div>
  )
}

/** Current location as a `next` param value. */
export function useNextParam(): string {
  const loc = useLocation()
  return encodeURIComponent(loc.pathname + loc.search)
}

/** Only lets a relative in-app path through (no open redirects). */
export function safeNext(raw: string | null | undefined, fallback = '/'): string {
  if (!raw) return fallback
  if (!raw.startsWith('/') || raw.startsWith('//') || raw.startsWith('/\\')) return fallback
  if (raw.startsWith('/login') || raw.startsWith('/secure')) return fallback
  return raw
}

/**
 * Requires a signed-in user. Users who still must enrol 2FA are held on
 * /secure until they finish (the server restricts their session anyway).
 */
export function RequireAuth({ children, allowEnrolment }: { children: ReactNode; allowEnrolment?: boolean }) {
  const { me, loading, error, refresh } = useSession()
  const next = useNextParam()
  if (loading) return <Splash />
  if (error && !me)
    return (
      <div className="splash">
        <EmptyState
          icon={IconWarning}
          title="Cloudify is not responding"
          description={errorMessage(error)}
          actions={<Button onClick={() => refresh()}>Try again</Button>}
        />
      </div>
    )
  if (!me) return <Navigate to={`/login?next=${next}`} replace />
  if (me.mustEnroll2fa && !allowEnrolment) return <Navigate to={`/secure?next=${next}`} replace />
  return <>{children}</>
}

/** Route-level grant check: shows a calm explanation instead of a broken page. */
export function RequireGrant({ check, children }: { check?: (a: Authz) => boolean; children: ReactNode }) {
  const { authz } = useSession()
  if (check && !check(authz))
    return (
      <EmptyState
        icon={IconLock}
        title="You don't have access to this page"
        description="Ask the owner of this Cloudify to give you the permission you need."
      />
    )
  return <>{children}</>
}
