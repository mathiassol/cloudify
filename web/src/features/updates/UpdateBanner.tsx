import { useState } from 'react'
import { Link, useLocation } from 'react-router'
import { Button, cx } from '../../components'
import { IconClose, IconShield, IconUpdate } from '../../icons'
import { useAuthz } from '../../lib/session'
import { canUpdate, useUpdateOverview, vlabel } from '../../lib/updates'

export const UPDATES_PATH = '/settings/updates'
const DISMISS_KEY = 'cfy.update.dismissed'

function readDismissed(): string | null {
  try {
    return localStorage.getItem(DISMISS_KEY)
  } catch {
    return null
  }
}

function writeDismissed(v: string) {
  try {
    localStorage.setItem(DISMISS_KEY, v)
  } catch {
    // Storage blocked (private mode): the banner simply comes back next time.
  }
}

/**
 * Slim app-shell banner for people who can install updates. Critical and
 * security releases use the stronger style and can't be dismissed; others
 * can be hidden per version.
 */
export function UpdateBanner() {
  const authz = useAuthz()
  const allowed = canUpdate(authz)
  const { pathname } = useLocation()
  const q = useUpdateOverview({ enabled: allowed })
  const [dismissed, setDismissed] = useState(readDismissed)

  const d = q.data
  if (!allowed || !d || !d.updateAvailable || d.plan?.status === 'running') return null
  if (pathname.startsWith(UPDATES_PATH)) return null
  const rel = d.available[0]
  if (!rel) return null
  // Nothing to act on when no online server can update itself (dev builds).
  if (!(d.nodes ?? []).some((n) => n.online && n.managed)) return null

  const strong = d.security || d.urgency === 'critical'
  if (!strong && dismissed === rel.version) return null

  const text = d.security
    ? `Security update ${vlabel(rel.version)} is available.`
    : d.urgency === 'critical'
      ? `Critical update ${vlabel(rel.version)} is available.`
      : `Cloudify ${vlabel(rel.version)} is available.`

  return (
    <div className={cx('update-banner', strong && 'update-banner--strong')} role={strong ? 'alert' : 'status'}>
      <div className="update-banner__inner">
        {d.security ? <IconShield size={18} /> : <IconUpdate size={18} />}
        <p className="update-banner__text">
          <strong>{text}</strong> <span className="update-banner__sum">{rel.downtime.summary}</span>
        </p>
        <Link to={UPDATES_PATH} className="btn btn--sm update-banner__cta">
          <span className="btn__label">Review update</span>
        </Link>
        {!strong && (
          <Button
            variant="ghost"
            size="sm"
            iconOnly
            icon={IconClose}
            aria-label={`Hide until the next version`}
            onClick={() => {
              writeDismissed(rel.version)
              setDismissed(rel.version)
            }}
          />
        )}
      </div>
    </div>
  )
}

/** Small "Updating…" pill shown in the shell while a plan runs. */
export function UpdatingIndicator({ className }: { className?: string }) {
  const q = useUpdateOverview()
  const plan = q.data?.plan
  if (!plan || plan.status !== 'running') return null
  const done = plan.progress.filter((p) => p.state === 'done').length
  return (
    <Link
      to={UPDATES_PATH}
      className={cx('updating-pill', className)}
      title={`${done} of ${plan.progress.length} servers done`}
      aria-label={`${plan.rollback ? 'Rolling back' : 'Updating'} Cloudify: ${done} of ${plan.progress.length} servers done. View progress.`}
    >
      <span className="spinner" aria-hidden />
      <span>{plan.rollback ? 'Rolling back' : 'Updating'}…</span>
      <span className="updating-pill__count tnum">
        {done}/{plan.progress.length}
      </span>
    </Link>
  )
}
