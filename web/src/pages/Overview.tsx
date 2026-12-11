import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { Avatar, EmptyState, Meter, PageHeader, Panel, Skeleton, StatusDot } from '../components'
import {
  IconAccount,
  IconChevronRight,
  IconCommand,
  IconDeploy,
  IconDevices,
  IconLock,
  IconNodes,
  IconPasskey,
  IconPhone,
  IconPods,
  IconRecovery,
} from '../icons'
import { api } from '../lib/api'
import { describeAction } from '../lib/audit'
import { pluralise, relativeTime } from '../lib/format'
import { formatMB, isProblem, podPath, uptime, useNodes, usePods } from '../lib/pods'
import { displayName, useSession } from '../lib/session'
import type { AuditEntry, Session, UserView } from '../lib/types'
import { PhaseBadge, PodGlyph } from '../features/pods/bits'

export function Overview() {
  const { me, authz } = useSession()
  if (!me) return null
  const name = displayName(me.user)
  const hasAnything = authz.owner || authz.grants.length > 0

  if (!hasAnything) return <WelcomeNoAccess name={name} />

  const canPods = authz.canAny('pods.view')
  const canNodes = authz.can('nodes.view')
  const canCreate = authz.can('pods.create')
  const canAddServer = authz.can('nodes.manage')

  return (
    <>
      <PageHeader
        title="Overview"
        description={`Signed in as ${name}.`}
        actions={
          (canCreate || canAddServer) && (
            <>
              {canAddServer && (
                <Link to="/nodes" className="btn">
                  <IconNodes size={18} />
                  <span className="btn__label">Add server</span>
                </Link>
              )}
              {canCreate && (
                <Link to="/deploy" className="btn btn--primary">
                  <IconDeploy size={18} />
                  <span className="btn__label">Deploy</span>
                </Link>
              )}
            </>
          )
        }
      />
      {canPods && <PodsSummary canCreate={canCreate} />}
      <div className="overview-grid">
        {canNodes && <NodesPanel />}
        <SecurityPanel />
        {authz.canAny('users.view') && <PeoplePanel />}
        {authz.canAny('audit.view') && <ActivityPanel />}
      </div>
    </>
  )
}

function PodsSummary({ canCreate }: { canCreate: boolean }) {
  const pods = usePods()
  const list = pods.data ?? []
  const running = list.filter((p) => p.status.phase === 'running').length
  const problems = list.filter(isProblem).length
  const stopped = list.filter((p) => p.desired === 'stopped').length
  const other = list.length - running - problems - stopped
  const recent = [...list].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)).slice(0, 6)

  if (pods.data && list.length === 0)
    return (
      <Panel className="mb-20">
        <EmptyState
          icon={IconPods}
          title={canCreate ? 'Deploy your first pod' : 'No pods shared with you yet'}
          description={
            canCreate
              ? 'A Minecraft server, a website, a database or any container image. Pick a template and Cloudify does the rest.'
              : 'When someone gives you access to a pod, it shows up here.'
          }
          actions={
            canCreate && (
              <Link to="/deploy" className="btn btn--primary">
                <IconDeploy size={18} />
                <span className="btn__label">Browse templates</span>
              </Link>
            )
          }
        />
      </Panel>
    )

  return (
    <Panel className="mb-20" title="Pods" actions={<Link to="/pods" className="panel-link">All pods</Link>} flush>
      <div className="pod-summary">
        <div className="pod-summary__counts">
          <Count n={running} label="Running" tone="success" loading={pods.isPending} />
          <Count n={stopped} label="Stopped" tone="neutral" loading={pods.isPending} />
          {other > 0 && <Count n={other} label="Starting" tone="accent" loading={pods.isPending} />}
          <Count n={problems} label="Need attention" tone={problems ? 'danger' : 'neutral'} loading={pods.isPending} />
        </div>
        {list.length > 0 && (
          <div className="pod-summary__bar" aria-hidden>
            {running > 0 && <span className="is-success" style={{ flex: running }} />}
            {other > 0 && <span className="is-accent" style={{ flex: other }} />}
            {stopped > 0 && <span className="is-neutral" style={{ flex: stopped }} />}
            {problems > 0 && <span className="is-danger" style={{ flex: problems }} />}
          </div>
        )}
      </div>
      <ul className="list">
        {pods.isPending
          ? [0, 1, 2].map((i) => (
              <li key={i}>
                <Skeleton width={36} height={36} radius={10} />
                <Skeleton width={160} />
              </li>
            ))
          : recent.map((p) => (
              <li key={p.name}>
                <PodGlyph pod={p} />
                <Link to={podPath(p.name)} className="list__main list-link">
                  <div className="list__title truncate">{p.name}</div>
                  <div className="list__meta truncate">
                    {p.nodeName || p.node}, {p.status.phase === 'running' && p.status.startedAt ? `up ${uptime(p.status.startedAt)}` : `updated ${relativeTime(p.updatedAt).toLowerCase()}`}
                  </div>
                </Link>
                <PhaseBadge pod={p} />
              </li>
            ))}
      </ul>
    </Panel>
  )
}

function Count({ n, label, tone, loading }: { n: number; label: string; tone: 'success' | 'neutral' | 'accent' | 'danger'; loading?: boolean }) {
  return (
    <div className="count">
      <span className={`count__n tnum count__n--${tone}`}>{loading ? <Skeleton width={24} height={22} /> : n}</span>
      <span className="count__label">{label}</span>
    </div>
  )
}

function NodesPanel() {
  const nodes = useNodes()
  const list = nodes.data ?? []
  const online = list.filter((n) => n.online).length
  return (
    <Panel
      title="Servers"
      description={nodes.data ? `${online} of ${pluralise(list.length, 'server')} online` : undefined}
      actions={<Link to="/nodes" className="panel-link">All servers</Link>}
      flush
    >
      <ul className="list">
        {nodes.isPending
          ? [0].map((i) => (
              <li key={i}>
                <Skeleton width="60%" />
              </li>
            ))
          : list.map((n) => {
              const hw = n.hardware
              return (
                <li key={n.id}>
                  <span className="list__icon">
                    <IconNodes size={20} />
                  </span>
                  <div className="list__main">
                    <div className="list__title truncate">{n.name}</div>
                    {hw.memoryMB > 0 ? (
                      <Meter ariaLabel="Memory in use" value={(hw.memoryMB - hw.memFreeMB) / hw.memoryMB} detail={`${formatMB(hw.memoryMB - hw.memFreeMB)} of ${formatMB(hw.memoryMB)} memory`} className="meter--inline" />
                    ) : (
                      <div className="list__meta">{[hw.os, hw.arch].filter(Boolean).join(', ')}</div>
                    )}
                  </div>
                  <StatusDot tone={n.online ? 'success' : 'danger'} label={n.online ? 'Online' : 'Offline'} />
                </li>
              )
            })}
      </ul>
    </Panel>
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
