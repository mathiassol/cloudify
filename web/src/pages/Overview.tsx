import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { Avatar, Badge, EmptyState, PageHeader, Panel, Skeleton, StatusDot } from '../components'
import { IconAccount, IconChevronRight, IconCommand, IconLock, IconPasskey, IconPhone, IconRecovery, IconDevices } from '../icons'
import { api } from '../lib/api'
import { describeAction } from '../lib/audit'
import { pluralise, relativeTime } from '../lib/format'
import { displayName, useSession } from '../lib/session'
import type { AuditEntry, Session, UserView } from '../lib/types'
import { APP_ROUTES } from '../routes'

export function Overview() {
  const { me, authz } = useSession()
  if (!me) return null
  const name = displayName(me.user)
  const hasAnything = authz.owner || authz.grants.length > 0

  if (!hasAnything) return <WelcomeNoAccess name={name} />

  const workloads = APP_ROUTES.filter((r) => r.nav?.group === 'workloads' && r.path !== '' && (!r.requires || r.requires(authz)))

  return (
    <>
      <PageHeader title="Overview" description={`Signed in as ${name}. Here is the state of your account and cluster.`} />
      <div className="overview-grid">
        <SecurityPanel />
        {authz.canAny('users.view') && <PeoplePanel />}
        {authz.canAny('audit.view') && <ActivityPanel />}
        {workloads.length > 0 && (
          <Panel title="Workloads" description="Pods, endpoints and nodes are being built next. Their pages are already in place." flush>
            <ul className="list">
              {workloads.map((r) => {
                const Icon = r.nav!.icon
                return (
                  <li key={r.path}>
                    <span className="list__icon">
                      <Icon size={20} />
                    </span>
                    <Link to={`/${r.path}`} className="list__main list-link">
                      <span className="list__title">{r.title}</span>
                    </Link>
                    <Badge>Coming next</Badge>
                  </li>
                )
              })}
            </ul>
          </Panel>
        )}
      </div>
    </>
  )
}

function WelcomeNoAccess({ name }: { name: string }) {
  return (
    <>
      <PageHeader title={`Welcome, ${name}`} description="Your account is ready." />
      <Panel>
        <EmptyState
          icon={IconLock}
          title="Nothing to see yet"
          description="The owner of this Cloudify decides what you can see and do. Once they give you access, your pods and tools show up here."
          actions={
            <Link to="/account" className="btn">
              <IconAccount size={18} />
              <span className="btn__label">Review your account</span>
            </Link>
          }
        />
      </Panel>
    </>
  )
}

function SecurityPanel() {
  const { me } = useSession()
  const sessions = useQuery({ queryKey: ['sessions'], queryFn: () => api<{ sessions: Session[] }>('/auth/sessions').then((r) => r.sessions) })
  if (!me) return null
  const u = me.user
  const lowCodes = u.totp && me.recoveryCodesLeft <= 3
  return (
    <Panel title="Your security" actions={<Link to="/account?tab=security" className="panel-link">Manage</Link>} flush>
      <ul className="list">
        <li>
          <span className="list__icon">
            <IconPhone size={20} />
          </span>
          <div className="list__main">
            <div className="list__title">Authenticator app</div>
            <div className="list__meta">{u.totp ? 'Codes are required at sign-in' : 'Not set up'}</div>
          </div>
          <StatusDot tone={u.totp ? 'success' : 'neutral'} label={u.totp ? 'On' : 'Off'} />
        </li>
        <li>
          <span className="list__icon">
            <IconPasskey size={20} />
          </span>
          <div className="list__main">
            <div className="list__title">Passkeys</div>
            <div className="list__meta">{u.passkeys ? pluralise(u.passkeys, 'passkey') : 'None yet'}</div>
          </div>
          <StatusDot tone={u.passkeys ? 'success' : 'neutral'} label={u.passkeys ? 'On' : 'Off'} />
        </li>
        {u.totp && (
          <li>
            <span className="list__icon">
              <IconRecovery size={20} />
            </span>
            <div className="list__main">
              <div className="list__title">Recovery codes</div>
              <div className="list__meta">{lowCodes ? 'Running low. Generate a new set.' : 'For when you lose your phone'}</div>
            </div>
            <StatusDot tone={lowCodes ? 'warning' : 'success'} label={`${me.recoveryCodesLeft} left`} />
          </li>
        )}
        <li>
          <span className="list__icon">
            <IconDevices size={20} />
          </span>
          <div className="list__main">
            <div className="list__title">Signed-in devices</div>
            <div className="list__meta">Browsers with an active session</div>
          </div>
          {sessions.data ? <span className="tnum">{sessions.data.length}</span> : <Skeleton width={20} />}
        </li>
      </ul>
    </Panel>
  )
}

function PeoplePanel() {
  const users = useQuery({ queryKey: ['users'], queryFn: () => api<{ users: UserView[] }>('/users').then((r) => r.users) })
  const list = users.data ?? []
  return (
    <Panel
      title="People"
      description={users.data ? pluralise(list.length, 'account') : undefined}
      actions={<Link to="/users" className="panel-link">All users</Link>}
      flush
    >
      <ul className="list">
        {users.isPending
          ? [0, 1, 2].map((i) => (
              <li key={i}>
                <Skeleton width={32} height={32} radius={10} />
                <Skeleton width={140} />
              </li>
            ))
          : list.slice(0, 5).map((u) => (
              <li key={u.id}>
                <Avatar name={displayName(u)} />
                <Link to={`/users/${u.id}`} className="list__main list-link">
                  <div className="list__title truncate">{displayName(u)}</div>
                  <div className="list__meta">{u.owner ? 'Owner' : u.disabled ? 'Disabled' : `Last seen ${relativeTime(u.lastLoginAt, 'never').toLowerCase()}`}</div>
                </Link>
                <IconChevronRight size={16} className="subtle" />
              </li>
            ))}
      </ul>
    </Panel>
  )
}

function ActivityPanel() {
  const audit = useQuery({
    queryKey: ['audit', 'recent'],
    queryFn: () => api<{ entries: AuditEntry[] }>('/audit', { query: { limit: 6 } }).then((r) => r.entries),
  })
  return (
    <Panel title="Recent activity" actions={<Link to="/audit" className="panel-link">Audit log</Link>} flush>
      {audit.data && audit.data.length === 0 ? (
        <EmptyState compact icon={IconCommand} title="No activity yet" />
      ) : (
        <ul className="list">
          {(audit.data ?? []).map((e) => (
            <li key={e.id}>
              <div className="list__main">
                <div className="list__title">{describeAction(e)}</div>
                <div className="list__meta">
                  {e.actor || 'System'}, {relativeTime(e.time).toLowerCase()}
                </div>
              </div>
            </li>
          ))}
          {audit.isPending &&
            [0, 1, 2].map((i) => (
              <li key={i}>
                <Skeleton width="70%" />
              </li>
            ))}
        </ul>
      )}
    </Panel>
  )
}
