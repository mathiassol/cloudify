import { useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Dialog,
  Disclosure,
  EmptyState,
  Panel,
  Skeleton,
  SkeletonText,
  StatusDot,
  Table,
  cx,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import {
  IconCheck,
  IconClock,
  IconDanger,
  IconExternal,
  IconHealth,
  IconInfo,
  IconRefresh,
  IconRollback,
  IconShield,
  IconUpdate,
  IconWarning,
} from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatDate, formatDateTime, relativeTime } from '../../lib/format'
import { useAuthz } from '../../lib/session'
import {
  PRIORITY_LABEL,
  STEP_LABEL,
  canUpdate,
  compareVersions,
  isActiveStep,
  isReconnecting,
  stepTone,
  uk,
  useReleases,
  useUpdateOverview,
  vlabel,
  type HistoryEntry,
  type NodeUpdateView,
  type PlanView,
  type ReleaseView,
  type UpdateOverview,
} from '../../lib/updates'
import { DowntimeBlock } from './DowntimeBlock'
import { Markdown } from './Markdown'

/** Settings → Updates. */
export function UpdatesTab() {
  const authz = useAuthz()
  const canManage = canUpdate(authz)
  const q = useUpdateOverview({ live: true })
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [picking, setPicking] = useState(false)

  const d = q.data
  const nodes = useMemo(() => d?.nodes ?? [], [d?.nodes])
  const names = useMemo(() => Object.fromEntries(nodes.map((n) => [n.id, n.name])), [nodes])
  const running = d?.plan?.status === 'running' ? d.plan : null
  // Any failure while a plan runs is almost always "the server you talk to is
  // restarting". Say so quietly instead of raising an error.
  const stale = q.isError && !!d
  const reconnecting = stale && (!!running || isReconnecting(q.error))

  const onPlan = (plan: PlanView) => {
    qc.setQueryData<UpdateOverview>(uk.overview, (o) => (o ? { ...o, plan } : o))
    void qc.invalidateQueries({ queryKey: uk.overview })
  }

  const startUpdate = async (version?: string) => {
    const r = await api<{ plan: PlanView }>('/system/update', { method: 'POST', body: version ? { version } : {} })
    onPlan(r.plan)
    toast.success(`Update to ${vlabel(r.plan.target)} started`, 'Servers update one at a time. You can follow along here.')
  }

  const check = useMutation({
    mutationFn: () => api<UpdateOverview>('/system/check', { method: 'POST' }),
    onSuccess: (r) => {
      qc.setQueryData(uk.overview, r)
      void qc.invalidateQueries({ queryKey: uk.releases })
    },
    onError: (e) => {
      toast.push({ tone: 'warning', title: "Couldn't check for updates", description: errorMessage(e) })
      void qc.invalidateQueries({ queryKey: uk.overview })
    },
  })

  if (q.isPending)
    return (
      <div className="stack updates" style={{ ['--gap' as string]: '20px' }}>
        <Panel padded>
          <div className="row" style={{ ['--gap' as string]: '14px' }}>
            <Skeleton width={44} height={44} radius={12} />
            <div className="grow stack" style={{ ['--gap' as string]: '8px' }}>
              <Skeleton width={180} height={18} />
              <Skeleton width={240} height={12} />
            </div>
          </div>
        </Panel>
        <Panel padded>
          <SkeletonText lines={4} />
        </Panel>
      </div>
    )

  if (!d)
    return (
      <Panel>
        <EmptyState
          icon={IconWarning}
          title="Couldn't load update status"
          description={errorMessage(q.error)}
          actions={<Button onClick={() => q.refetch()}>Try again</Button>}
        />
      </Panel>
    )

  const featured = d.available[0] ?? null
  const unmanaged = nodes.filter((n) => !n.managed)
  const updatable = nodes.filter((n) => n.online && n.managed)
  const blockedReason = !canManage
    ? 'Ask the owner for the "Update Cloudify" permission to install updates.'
    : running
      ? 'An update is already running.'
      : updatable.length === 0
        ? 'None of the online servers can update themselves.'
        : null

  const confirmUpdate = (rel: ReleaseView) => {
    const downgrade = compareVersions(rel.version, d.current) < 0
    const targets = nodes.filter((n) => n.online && n.managed && n.version !== rel.version)
    confirm({
      title: downgrade ? `Downgrade to ${vlabel(rel.version)}?` : `Update to ${vlabel(rel.version)}?`,
      confirmLabel: downgrade ? `Downgrade to ${vlabel(rel.version)}` : 'Update now',
      variant: downgrade ? 'danger' : 'primary',
      onConfirm: () => startUpdate(rel.version),
      children: (
        <div className="stack">
          <DowntimeBlock downtime={rel.downtime} impact={rel.impact} compact />
          <OrderNote targets={targets} rolling={rel.downtime.rolling} />
          <p className="muted small">
            Each server is health-checked after it restarts. If one doesn't pass, it goes back to the version it runs now by itself, and the
            update stops there.
          </p>
          {downgrade && (
            <Callout tone="warning" icon={IconWarning}>
              {vlabel(rel.version)} is older than what you run now. Fixes released after it will be gone until you update again.
            </Callout>
          )}
        </div>
      ),
    })
  }

  const rollbackable = nodes.filter((n) => n.online && n.previous)
  const confirmRollback = () =>
    confirm({
      title: 'Roll back to the previous version?',
      confirmLabel: 'Roll back',
      variant: 'danger',
      onConfirm: async () => {
        const r = await api<{ plan: PlanView }>('/system/rollback', { method: 'POST' })
        onPlan(r.plan)
        toast.success('Rollback started')
      },
      children: (
        <div className="stack">
          <ul className="rollback-list">
            {rollbackable.map((n) => (
              <li key={n.id}>
                <span className="truncate">{n.name}</span>
                <span className="mono">
                  {vlabel(n.version)} <span className="subtle">to</span> {vlabel(n.previous)}
                </span>
              </li>
            ))}
          </ul>
          <DowntimeBlock downtime={d.rollbackEstimate} compact />
          <p className="muted small">The previous version is already on each server, so nothing is downloaded and switching back is quick.</p>
        </div>
      ),
    })

  const confirmCancel = () =>
    confirm({
      title: 'Stop the update?',
      confirmLabel: 'Stop update',
      cancelLabel: 'Keep updating',
      variant: 'danger',
      description:
        'A server that is restarting right now finishes and is health-checked as usual. Servers still waiting keep the version they run now.',
      onConfirm: async () => {
        await api('/system/update/cancel', { method: 'POST' })
        void qc.invalidateQueries({ queryKey: uk.overview })
        toast.success('Update stopped')
      },
    })

  return (
    <div className="stack updates" style={{ ['--gap' as string]: '20px' }}>
      <StatusHeader
        data={d}
        stale={stale && !reconnecting}
        onCheck={canManage ? () => check.mutate() : undefined}
        checking={check.isPending}
        featured={featured}
      />

      {running && (
        <PlanProgress plan={running} names={names} reconnecting={reconnecting} onCancel={canManage ? confirmCancel : undefined} />
      )}
      {!running && d.lastPlan && <PlanOutcome plan={d.lastPlan} names={names} />}
      <ReloadHint current={d.current} />

      {unmanaged.length > 0 && <UnmanagedNote nodes={unmanaged} all={updatable.length === 0} />}

      {running ? null : featured ? (
        <ReleaseCard
          release={featured}
          urgency={d.urgency}
          security={d.security}
          also={d.available.slice(1)}
          onUpdate={() => confirmUpdate(featured)}
          blockedReason={blockedReason}
          onPick={canManage ? () => setPicking(true) : undefined}
        />
      ) : (
        canManage &&
        updatable.length > 0 && (
          <div className="row updates__pick">
            <Button variant="ghost" size="sm" onClick={() => setPicking(true)}>
              Install a specific version
            </Button>
          </div>
        )
      )}

      <ServersPanel
        nodes={nodes}
        plan={running}
        onRollback={canManage && rollbackable.length > 0 && !running ? confirmRollback : undefined}
      />

      <HistoryPanel history={d.history ?? []} />

      {picking && (
        <VersionPicker
          current={d.current}
          nodes={nodes}
          blockedReason={blockedReason}
          onClose={() => setPicking(false)}
          onChoose={(rel) => {
            setPicking(false)
            confirmUpdate(rel)
          }}
        />
      )}
      {confirmNode}
    </div>
  )
}

/* ---------------------------------------------------------------- status */

function StatusHeader({
  data: d,
  stale,
  onCheck,
  checking,
  featured,
}: {
  data: UpdateOverview
  stale: boolean
  onCheck?: () => void
  checking: boolean
  featured: ReleaseView | null
}) {
  const dev = !/^\d/.test(d.current)
  const strong = featured && (featured.security || featured.priority === 'critical')
  const state = d.plan?.status === 'running'
    ? 'Updating now.'
    : featured
      ? `${vlabel(featured.version)} is available.`
      : d.latest || !dev
        ? "You're on the latest version."
        : 'No releases found yet.'
  return (
    <Panel padded className="update-status">
      <div className={cx('update-status__mark', featured && 'is-available', strong && 'is-strong', !featured && dev && 'is-neutral')}>
        {featured ? <IconUpdate size={24} /> : dev ? <IconInfo size={24} /> : <IconCheck size={24} />}
      </div>
      <div className="grow">
        <h2 className="update-status__title">
          Cloudify <span className="mono">{vlabel(d.current)}</span>
          {dev && <Badge>Development build</Badge>}
        </h2>
        <p className="update-status__meta">
          {state} Last checked {relativeTime(d.checkedAt, 'never').toLowerCase()}
          {d.channel && d.channel !== 'stable' ? `, ${d.channel} channel` : ''}.
          {stale && ' Showing the last known status.'}
        </p>
        {d.checkError && (
          <p className="update-status__error">
            <IconInfo size={16} />
            <span>
              The release server couldn't be reached on the last check, so newer versions may be missing here. Cloudify tries again by itself
              every few hours.
              <span className="mono subtle update-status__detail">{d.checkError}</span>
            </span>
          </p>
        )}
      </div>
      {onCheck && (
        <Button icon={IconRefresh} onClick={onCheck} loading={checking} className="update-status__btn">
          Check now
        </Button>
      )}
    </Panel>
  )
}

/* ---------------------------------------------------------------- release */

function PriorityBadges({ rel, showNormal }: { rel: ReleaseView; showNormal?: boolean }) {
  return (
    <>
      {rel.security && (
        <Badge tone="danger">
          <IconShield size={12} /> Security update
        </Badge>
      )}
      {rel.priority === 'critical' && <Badge tone="danger">{PRIORITY_LABEL.critical}</Badge>}
      {rel.priority === 'high' && <Badge tone="warning">{PRIORITY_LABEL.high}</Badge>}
      {showNormal && rel.priority === 'low' && <Badge>{PRIORITY_LABEL.low}</Badge>}
      {rel.prerelease && <Badge>Beta</Badge>}
    </>
  )
}

const RANK: Record<string, number> = { low: 1, normal: 2, high: 3, critical: 4 }

function ReleaseCard({
  release: r,
  urgency,
  security,
  also,
  onUpdate,
  onPick,
  blockedReason,
}: {
  release: ReleaseView
  urgency: UpdateOverview['urgency']
  security: boolean
  also: ReleaseView[]
  onUpdate: () => void
  onPick?: () => void
  blockedReason: string | null
}) {
  // Updating to the newest release also installs every pending one, so the
  // card carries the most urgent marking among them.
  const eff: ReleaseView = {
    ...r,
    security: r.security || security,
    priority: urgency && RANK[urgency] > (RANK[r.priority] ?? 0) ? urgency : r.priority,
  }
  const inherited = also.find((a) => (eff.security && a.security && !r.security) || (eff.priority !== r.priority && a.priority === eff.priority))
  const strong = eff.security || eff.priority === 'critical'
  return (
    <Panel className={cx('release', strong && 'release--strong')}>
      <div className="release__head">
        <div className="grow">
          <div className="release__title">
            <h2>
              Cloudify <span className="mono">{vlabel(r.version)}</span>
            </h2>
            <PriorityBadges rel={eff} />
          </div>
          <p className="release__date">
            Released {formatDate(r.publishedAt, 'recently')}
            {inherited && `. Includes ${inherited.security ? 'the security fix' : 'the important fix'} from ${vlabel(inherited.version)}.`}
          </p>
        </div>
      </div>
      {r.summary && <p className="release__summary">{r.summary}</p>}

      <DowntimeBlock downtime={r.downtime} impact={r.impact} />

      {r.notes && (
        <Disclosure summary="Release notes" defaultOpen={strong || r.notes.length < 600}>
          <Markdown source={r.notes} />
          {r.pageUrl && (
            <a className="release__link" href={r.pageUrl} target="_blank" rel="noreferrer noopener">
              <IconExternal size={16} /> Full release page
            </a>
          )}
        </Disclosure>
      )}
      {also.length > 0 && (
        <Disclosure summary={`Also includes ${also.length === 1 ? 'one earlier release' : `${also.length} earlier releases`}`}>
          <ul className="release__also">
            {also.map((a) => (
              <li key={a.version}>
                <div className="row">
                  <span className="mono">{vlabel(a.version)}</span>
                  <PriorityBadges rel={a} />
                </div>
                {a.summary && <p className="muted">{a.summary}</p>}
              </li>
            ))}
          </ul>
        </Disclosure>
      )}

      <footer className="release__foot">
        {blockedReason && <span className="release__blocked muted">{blockedReason}</span>}
        <div className="row release__actions">
          {onPick && (
            <Button variant="ghost" onClick={onPick}>
              Install a specific version
            </Button>
          )}
          <Button variant="primary" icon={IconUpdate} onClick={onUpdate} disabled={!!blockedReason}>
            Update now
          </Button>
        </div>
      </footer>
    </Panel>
  )
}

function OrderNote({ targets, rolling }: { targets: NodeUpdateView[]; rolling: boolean }) {
  if (targets.length === 0) return null
  if (targets.length === 1) return <p className="small">{targets[0].name} updates and restarts once.</p>
  return (
    <p className="small">
      {targets.length} servers update {rolling ? 'one at a time, the busiest last' : 'in turn'}: {listNames(targets.map((t) => t.name))}.
    </p>
  )
}

/* ---------------------------------------------------------------- progress */

function PlanProgress({
  plan,
  names,
  reconnecting,
  onCancel,
}: {
  plan: PlanView
  names: Record<string, string>
  reconnecting: boolean
  onCancel?: () => void
}) {
  const done = plan.progress.filter((p) => p.state === 'done').length
  const title = plan.rollback ? 'Rolling back' : `Updating to ${vlabel(plan.target)}`
  return (
    <Panel
      className="plan"
      title={
        <span className="row">
          <span className="spinner" aria-hidden /> {title}
        </span>
      }
      description={`${done} of ${plan.progress.length} ${plan.progress.length === 1 ? 'server' : 'servers'} done. ${plan.downtime.summary}`}
      actions={
        onCancel && (
          <Button variant="ghost" size="sm" onClick={onCancel}>
            Stop update
          </Button>
        )
      }
    >
      <div className={cx('plan__reconnect', reconnecting && 'is-visible')} role="status" aria-live="polite">
        {reconnecting && (
          <>
            <span className="spinner" aria-hidden />
            Reconnecting. The server you're connected to is restarting; this page picks up again by itself.
          </>
        )}
      </div>
      <Steps plan={plan} names={names} />
    </Panel>
  )
}

function Steps({ plan, names }: { plan: PlanView; names: Record<string, string> }) {
  return (
    <ol className="ustep-list">
      {plan.progress.map((p, i) => {
        const tone = stepTone(p.state)
        const active = isActiveStep(p.state)
        return (
          <li key={p.node} className={cx('ustep', `ustep--${tone}`, active && 'is-active')}>
            <span className="ustep__marker" aria-hidden>
              {p.state === 'done' ? (
                <IconCheck size={16} />
              ) : p.state === 'rolled-back' ? (
                <IconRollback size={16} />
              ) : p.state === 'failed' ? (
                <IconDanger size={16} />
              ) : p.state === 'probation' ? (
                <IconHealth size={16} />
              ) : (
                i + 1
              )}
            </span>
            <div className="ustep__main">
              <div className="ustep__title">
                <span className="truncate">{names[p.node] ?? p.node}</span>
                <Badge tone={tone}>{STEP_LABEL[p.state] ?? p.state}</Badge>
              </div>
              <div className="ustep__meta">
                {(p.from || p.to) && (
                  <span className="mono">
                    {p.from ? vlabel(p.from) : '...'} <span className="subtle">to</span> {p.to ? vlabel(p.to) : 'previous'}
                  </span>
                )}
                <span title={formatDateTime(p.updatedAt, '')}>{relativeTime(p.updatedAt, '')}</span>
              </div>
              {(p.message || p.state === 'probation') && (
                <p className="ustep__msg">
                  {p.message || 'Restarted. Watching it for a few minutes before moving on to the next server.'}
                </p>
              )}
            </div>
          </li>
        )
      })}
    </ol>
  )
}

function PlanOutcome({ plan, names }: { plan: PlanView; names: Record<string, string> }) {
  // Only the most recent outcome, and only while it is news (a day).
  const age = Date.now() - new Date(plan.createdAt).getTime()
  if (!(age < 24 * 3600_000) && plan.status === 'done') return null
  if (!(age < 7 * 24 * 3600_000)) return null

  const reverted = plan.progress.filter((p) => p.state === 'rolled-back' || p.state === 'failed')
  const what = plan.rollback ? 'rollback' : `update to ${vlabel(plan.target)}`
  const details = (
    <Disclosure summary="Details" className="outcome__details">
      <Steps plan={plan} names={names} />
    </Disclosure>
  )

  if (plan.status === 'done')
    return (
      <Callout tone="success" icon={IconCheck} title={plan.rollback ? 'Rollback finished' : `Updated to ${vlabel(plan.target)}`}>
        <p>Started {relativeTime(plan.createdAt).toLowerCase()}. Every server in it passed its health check.</p>
        {details}
      </Callout>
    )

  if (plan.status === 'cancelled')
    return (
      <Callout icon={IconInfo} title={`The ${what} was stopped`}>
        <p>Servers that had already finished stay on their new version. The others kept the version they were running.</p>
        {details}
      </Callout>
    )

  return (
    <Callout tone="warning" icon={IconRollback} title={`The ${what} didn't finish`}>
      {reverted.length > 0 ? (
        reverted.map((p) => (
          <p key={p.node}>
            {names[p.node] ?? p.node} {p.state === 'rolled-back' ? 'did not pass its health check, so it' : 'ran into a problem and'} was
            automatically returned to {p.from ? vlabel(p.from) : 'its previous version'}
            {p.message ? ` (${p.message.replace(/\.$/, '')})` : ''}.
          </p>
        ))
      ) : (
        <p>{plan.message ? capital(plan.message) : 'The update stopped before any server switched versions.'}</p>
      )}
      <p>Nothing else was touched: the other servers, your pods and your data are as they were.</p>
      {details}
    </Callout>
  )
}

/** After this server switched versions the loaded console is stale. */
function ReloadHint({ current }: { current: string }) {
  const first = useRef(current)
  if (current === first.current) return null
  return (
    <Callout tone="accent" icon={IconUpdate} title={`This server now runs ${vlabel(current)}`}>
      <div className="row row--between">
        <span>Reload the page to use the updated console.</span>
        <Button size="sm" onClick={() => window.location.reload()}>
          Reload
        </Button>
      </div>
    </Callout>
  )
}

function UnmanagedNote({ nodes, all }: { nodes: NodeUpdateView[]; all: boolean }) {
  const list = nodes.map((n) => n.name).join(', ')
  return (
    <Callout icon={IconInfo} title={all ? "This Cloudify can't update itself yet" : 'Some servers update manually'}>
      {all ? 'Your servers run ' : `${list} ${nodes.length === 1 ? 'runs' : 'run'} `}a development build or a manual install, which can't switch
      versions in place. Reinstall with the Cloudify installer script to get one-click updates and instant rollback; your pods and data are kept.
    </Callout>
  )
}

/* ---------------------------------------------------------------- servers */

function ServersPanel({ nodes, plan, onRollback }: { nodes: NodeUpdateView[]; plan: PlanView | null; onRollback?: () => void }) {
  const stepFor = (id: string) => plan?.progress.find((p) => p.node === id)
  const cols: Column<NodeUpdateView>[] = [
    {
      key: 'name',
      header: 'Server',
      primary: true,
      render: (n) => (
        <div className="row">
          <span className="truncate cell-strong">{n.name}</span>
          {!n.managed && <Badge>Manual install</Badge>}
        </div>
      ),
    },
    {
      key: 'state',
      header: 'Status',
      render: (n) => {
        const s = stepFor(n.id)
        if (n.phase === 'probation' || s?.state === 'probation')
          return (
            <Badge tone="accent">
              <IconHealth size={12} /> Health-checking
            </Badge>
          )
        if (s && isActiveStep(s.state)) return <Badge tone="accent">{STEP_LABEL[s.state]}</Badge>
        return <StatusDot tone={n.online ? 'success' : 'danger'} label={n.online ? 'Online' : 'Offline'} />
      },
    },
    { key: 'version', header: 'Version', render: (n) => <span className="mono">{vlabel(n.version)}</span> },
    {
      key: 'previous',
      header: 'On standby',
      render: (n) =>
        n.previous ? (
          <span title="Kept on disk for an instant rollback">
            <span className="mono">{vlabel(n.previous)}</span>
          </span>
        ) : (
          <span className="subtle">None</span>
        ),
    },
  ]
  return (
    <Panel
      title="Servers"
      description="The version each server runs, and the previous one it keeps ready for an instant rollback."
      flush
      actions={
        onRollback && (
          <Button size="sm" icon={IconRollback} onClick={onRollback}>
            Roll back
          </Button>
        )
      }
    >
      <Table columns={cols} rows={nodes} rowKey={(n) => n.id} caption="Server versions" empty={<p className="pad-x muted">No servers found.</p>} />
    </Panel>
  )
}

/* ---------------------------------------------------------------- history */

function HistoryPanel({ history }: { history: HistoryEntry[] }) {
  return (
    <Panel title="History" description="Version changes on each server, newest first." flush>
      {history.length === 0 ? (
        <EmptyState compact icon={IconClock} title="No version changes yet" description="Updates and rollbacks show up here." />
      ) : (
        <ul className="list">
          {history.map((h) => {
            const ok = h.result === 'success'
            return (
              <li key={h.id}>
                <span className={cx('list__icon', `history-icon--${h.result}`)}>
                  {ok ? <IconCheck size={18} /> : h.result === 'rolled-back' ? <IconRollback size={18} /> : <IconDanger size={18} />}
                </span>
                <div className="list__main">
                  <div className="list__title">
                    {h.nodeName || h.node}{' '}
                    <span className="mono muted">
                      {vlabel(h.from)} <span className="subtle">to</span> {vlabel(h.to)}
                    </span>
                  </div>
                  <div className="list__meta">
                    {ok
                      ? compareVersions(h.to, h.from) < 0
                        ? 'Switched back'
                        : 'Updated'
                      : h.result === 'rolled-back'
                        ? `Returned to ${vlabel(h.from)} automatically`
                        : 'Failed, kept the old version'}
                    {h.reason ? `: ${h.reason.replace(/\.$/, '')}` : ''}
                  </div>
                </div>
                <span className="muted small" title={formatDateTime(h.finished)}>
                  {relativeTime(h.finished)}
                </span>
              </li>
            )
          })}
        </ul>
      )}
    </Panel>
  )
}

/* ---------------------------------------------------------------- picker */

function VersionPicker({
  current,
  nodes,
  blockedReason,
  onClose,
  onChoose,
}: {
  current: string
  nodes: NodeUpdateView[]
  blockedReason: string | null
  onClose: () => void
  onChoose: (r: ReleaseView) => void
}) {
  const q = useReleases()
  const [sel, setSel] = useState<string | null>(null)
  const list = q.data ?? []
  const chosen = list.find((r) => r.version === sel) ?? null
  const online = nodes.filter((n) => n.online)
  const everywhere = (r: ReleaseView) => online.length > 0 && online.every((n) => n.version === r.version)
  const downgrade = chosen ? compareVersions(chosen.version, current) < 0 : false

  return (
    <Dialog
      open
      wide
      onClose={onClose}
      title="Install a specific version"
      description="Pick any signed release. Going to an older one is a downgrade."
      onSubmit={() => chosen && onChoose(chosen)}
      footer={
        <>
          {blockedReason && <span className="muted small grow">{blockedReason}</span>}
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" variant={downgrade ? 'danger' : 'primary'} disabled={!chosen || !!blockedReason || everywhere(chosen)}>
            {chosen ? (downgrade ? `Downgrade to ${vlabel(chosen.version)}` : `Install ${vlabel(chosen.version)}`) : 'Choose a version'}
          </Button>
        </>
      }
    >
      {q.isPending ? (
        <SkeletonText lines={5} />
      ) : q.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(q.error)}
        </Callout>
      ) : list.length === 0 ? (
        <EmptyState compact icon={IconUpdate} title="No releases available" description="No signed releases were found on the release server." />
      ) : (
        <div className="stack">
          <div className="versions" role="radiogroup" aria-label="Versions">
            {list.map((r) => {
              const older = compareVersions(r.version, current) < 0
              const isCurrent = everywhere(r)
              return (
                <label key={r.version} className={cx('version-opt', sel === r.version && 'is-selected', isCurrent && 'is-current')}>
                  <input
                    type="radio"
                    name="version"
                    value={r.version}
                    checked={sel === r.version}
                    disabled={isCurrent}
                    onChange={() => setSel(r.version)}
                  />
                  <div className="grow">
                    <div className="row">
                      <span className="mono version-opt__v">{vlabel(r.version)}</span>
                      {isCurrent && <Badge tone="success">Running</Badge>}
                      {!isCurrent && older && <Badge>Downgrade</Badge>}
                      <PriorityBadges rel={r} showNormal />
                      <span className="subtle small version-opt__date">{formatDate(r.publishedAt, '')}</span>
                    </div>
                    {r.summary && <p className="version-opt__summary">{r.summary}</p>}
                  </div>
                </label>
              )
            })}
          </div>
          {chosen && <DowntimeBlock downtime={chosen.downtime} impact={chosen.impact} compact />}
        </div>
      )}
    </Dialog>
  )
}

function capital(s: string) {
  return s ? s[0].toUpperCase() + s.slice(1) : s
}

function listNames(names: string[]) {
  return names.length <= 1 ? (names[0] ?? '') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
}
