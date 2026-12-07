import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Button,
  Callout,
  Dialog,
  Disclosure,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  Segmented,
  Select,
  Switch,
  Table,
  Textarea,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import { IconCheck, IconCloud, IconInfo, IconMore, IconRestart, IconTrash, IconUpload, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatDateTime, relativeTime } from '../../lib/format'
import { formatBytes, podPath, useNodes } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import { bk, retentionLabel, scheduleLabel, type BackupSnapshot, type Plan, type PodBackup, type PointInTime } from '../../lib/backups'
import type { Pod } from '../../lib/workloads'
import { RunsTable, RunStatusBadge } from './bits'

const EVERY = [
  { key: '1', label: 'Hourly' },
  { key: '6', label: 'Every 6 h' },
  { key: '12', label: 'Twice a day' },
  { key: '24', label: 'Daily' },
  { key: '168', label: 'Weekly' },
] as const

const DEFAULT_PLAN: Omit<Plan, 'pod' | 'destination'> = {
  enabled: true,
  everyHours: 24,
  hour: 3,
  retention: { last: 3, daily: 7, weekly: 4, monthly: 6 },
  mode: 'live',
  dumps: 'auto',
  preHook: '',
  postHook: '',
  verify: true,
}

/** Pod → Backups: off-site backup plan, stored backups, restores. */
export function PodBackupsTab({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const canManage = authz.can('pods.manage', `pod:${pod.name}`)
  const canSettings = authz.canAny('settings.manage')
  const qc = useQueryClient()
  const toast = useToast()
  const q = useQuery({
    queryKey: bk.pod(pod.name),
    queryFn: () => api<PodBackup>(`${podPath(pod.name)}/backup`),
    refetchInterval: (query) => (query.state.data?.runs.some((r) => r.status === 'running') ? 3000 : 20000),
  })
  const plan = q.data?.plan
  const running = q.data?.runs.find((r) => r.status === 'running')
  const snaps = useQuery({
    queryKey: bk.snapshots(pod.name, plan?.destination),
    queryFn: () => api<{ snapshots: BackupSnapshot[] }>(`${podPath(pod.name)}/backup/snapshots`),
    enabled: !!plan,
  })
  // Refresh the stored list when a run finishes.
  const lastDone = q.data?.runs.find((r) => r.status !== 'running')?.id
  useEffect(() => {
    if (lastDone) qc.invalidateQueries({ queryKey: ['backups', 'snapshots', pod.name] })
  }, [lastDone, pod.name, qc])
  const [restoring, setRestoring] = useState<BackupSnapshot | null>(null)
  const refresh = () => qc.invalidateQueries({ queryKey: bk.pod(pod.name) })

  const start = useMutation({
    mutationFn: (what: 'run' | 'verify') => api(`${podPath(pod.name)}/backup/${what}`, { method: 'POST' }),
    onSuccess: (_, what) => {
      refresh()
      toast.success(what === 'run' ? 'Backup started' : 'Test restore started')
    },
    onError: (e) => toast.error(e, 'Could not start'),
  })

  if (q.isError) return <EmptyState icon={IconWarning} title="Could not load backups" description={errorMessage(q.error)} />
  if (q.isPending) return <Panel title="Backups">Loading…</Panel>

  const readyDests = q.data.destinations.filter((d) => d.ready)
  if (!plan && readyDests.length === 0) {
    return (
      <EmptyState
        icon={IconCloud}
        title="Back this pod up off-site"
        description="Encrypted, incremental backups to S3-compatible storage, an SFTP account or a mounted folder, with database dumps for PostgreSQL, MySQL, MariaDB and MongoDB. First add a destination."
        actions={
          canSettings ? (
            <Link to="/settings/backups" className="btn btn--primary">
              <span className="btn__label">Add a destination</span>
            </Link>
          ) : (
            <span className="muted">Ask an administrator to add a backup destination under Settings → Backups.</span>
          )
        }
      />
    )
  }

  const snapCols: Column<BackupSnapshot>[] = [
    {
      key: 'when',
      header: 'Backup',
      primary: true,
      render: (s) => (
        <div>
          <div style={{ fontWeight: 550 }} title={formatDateTime(s.time)}>
            {relativeTime(s.time)}
          </div>
          <div className="muted mono" style={{ fontSize: 12 }}>
            {formatDateTime(s.time)} · {s.shortId}
          </div>
        </div>
      ),
    },
    { key: 'size', header: 'Size', render: (s) => <span className="tnum muted">{formatBytes(s.size ?? 0)}</span> },
    { key: 'added', header: 'New data', hideOnMobile: true, render: (s) => <span className="tnum muted">{formatBytes(s.added ?? 0)}</span> },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (s) =>
        canManage && (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label="Backup actions" />}
            items={[{ label: 'Restore…', icon: IconRestart, onSelect: () => setRestoring(s) }]}
          />
        ),
    },
  ]

  return (
    <div className="stack" style={{ ['--gap' as string]: '24px' }}>
      {plan && (
        <Panel
          title="Off-site backups"
          description={
            <>
              {scheduleLabel(plan)} to <strong>{q.data.destinations.find((d) => d.id === plan.destination)?.name ?? 'a removed destination'}</strong>, keeping{' '}
              {retentionLabel(plan.retention)}.{plan.nextAt && plan.enabled && <> Next {relativeTime(plan.nextAt).toLowerCase()}.</>}
            </>
          }
          actions={
            canManage && (
              <div className="row" style={{ ['--gap' as string]: '6px' }}>
                <Button size="sm" variant="ghost" icon={IconCheck} disabled={!!running || !plan.lastOk} loading={start.isPending && start.variables === 'verify'} onClick={() => start.mutate('verify')}>
                  Test restore
                </Button>
                <Button size="sm" variant="primary" icon={IconUpload} disabled={!!running} loading={start.isPending && start.variables === 'run'} onClick={() => start.mutate('run')}>
                  Back up now
                </Button>
              </div>
            )
          }
        >
          <div className="stack" style={{ ['--gap' as string]: '10px' }}>
            {running && (
              <Callout tone="accent" icon={IconInfo} title={running.kind === 'backup' ? 'Backing up' : running.kind === 'restore' ? 'Restoring' : 'Testing a restore'}>
                {running.message || 'Starting…'}
              </Callout>
            )}
            {!running && plan.lastRun?.status === 'failed' && (
              <Callout tone="danger" icon={IconWarning} title={`The last backup failed ${relativeTime(plan.lastRun.startedAt).toLowerCase()}`}>
                {plan.lastRun.error}
              </Callout>
            )}
            <div className="row" style={{ ['--gap' as string]: '18px', fontSize: 13.5 }}>
              <span>
                <span className="muted">Last good backup </span>
                {plan.lastOk ? `${relativeTime(plan.lastOk.startedAt).toLowerCase()} (${formatBytes(plan.lastOk.bytes ?? 0)})` : 'none yet'}
              </span>
              <span>
                <span className="muted">Restore tested </span>
                {plan.lastVerify ? (
                  <>
                    <RunStatusBadge run={plan.lastVerify} /> {relativeTime(plan.lastVerify.startedAt).toLowerCase()}
                  </>
                ) : plan.verify ? (
                  'weekly, not yet'
                ) : (
                  'off'
                )}
              </span>
              {plan.app && (
                <span>
                  <span className="muted">Consistency </span>
                  {plan.app}
                </span>
              )}
            </div>
          </div>
        </Panel>
      )}
      {plan && (
        <Panel flush title="Stored backups" description="Restore one in place, onto another server, or as a new pod.">
          {snaps.isError ? (
            <EmptyState compact icon={IconWarning} title="Could not list backups" description={errorMessage(snaps.error)} />
          ) : (
            <Table
              caption="Stored backups"
              columns={snapCols}
              rows={snaps.data?.snapshots}
              loading={snaps.isPending}
              rowKey={(s) => s.id}
              empty={<EmptyState compact icon={IconCloud} title="No backups yet" description={running ? 'The first backup is running.' : 'The first one starts within a minute of saving the plan.'} />}
            />
          )}
        </Panel>
      )}
      <PlanPanel key={JSON.stringify(plan ?? null)} pod={pod} data={q.data} canManage={canManage} />
      {q.data.runs.length > 0 && (
        <Panel flush title="Activity">
          <RunsTable runs={q.data.runs} />
        </Panel>
      )}
      {restoring && (
        <RestoreDialog
          pod={pod}
          snapshot={restoring}
          snapshots={snaps.data?.snapshots ?? []}
          pitr={q.data?.pointInTime?.active && q.data.plan?.pointInTime ? q.data.pointInTime : undefined}
          onClose={() => setRestoring(null)}
        />
      )}
    </div>
  )
}

function PlanPanel({ pod, data, canManage }: { pod: Pod; data: PodBackup; canManage: boolean }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const ready = data.destinations.filter((d) => d.ready)
  const v = data.plan
  const initial: Plan = v
    ? {
        pod: v.pod,
        destination: v.destination,
        enabled: v.enabled,
        everyHours: v.everyHours,
        hour: v.hour,
        retention: { ...v.retention },
        mode: v.mode,
        dumps: v.dumps,
        preHook: v.preHook ?? '',
        postHook: v.postHook ?? '',
        verify: v.verify,
        pointInTime: !!v.pointInTime,
      }
    : { ...DEFAULT_PLAN, pod: pod.name, destination: ready[0]?.id ?? '', pointInTime: false }
  const [p, setP] = useState<Plan>(initial)
  const dirty = JSON.stringify(p) !== JSON.stringify(initial)
  const isNew = !data.plan
  const save = useMutation({
    mutationFn: () => {
      const body: Omit<Plan, 'pod'> = {
        destination: p.destination,
        enabled: p.enabled,
        everyHours: p.everyHours,
        hour: p.hour,
        retention: p.retention,
        mode: p.mode,
        dumps: p.dumps,
        preHook: p.preHook,
        postHook: p.postHook,
        verify: p.verify,
        pointInTime: p.pointInTime,
        windowDays: v?.windowDays,
      }
      return api(`${podPath(pod.name)}/backup`, { method: 'PUT', body })
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: bk.pod(pod.name) })
      qc.invalidateQueries({ queryKey: bk.overview })
      toast.success(isNew ? 'Backups turned on' : 'Backup plan saved', isNew ? 'The first backup starts within a minute.' : undefined)
    },
  })
  const remove = () =>
    confirm({
      title: 'Stop backing up this pod?',
      description: 'No new backups are made. The backups already stored stay at the destination and can still be restored.',
      confirmLabel: 'Stop backups',
      variant: 'danger',
      onConfirm: async () => {
        await api(`${podPath(pod.name)}/backup`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: bk.pod(pod.name) })
        qc.invalidateQueries({ queryKey: bk.overview })
      },
    })
  const setR = (k: keyof Plan['retention'], v: string) => setP({ ...p, retention: { ...p.retention, [k]: Math.max(0, Math.min(1000, Number(v) || 0)) } })
  const app = data.app

  return (
    <Panel
      title={isNew ? 'Turn on off-site backups' : 'Backup plan'}
      description={isNew ? 'Encrypted on this server before upload; after the first backup only changes are sent.' : undefined}
      footer={
        canManage && (
          <>
            {!isNew && (
              <Button variant="ghost" icon={IconTrash} onClick={remove} style={{ marginRight: 'auto' }}>
                Stop backups
              </Button>
            )}
            {!isNew && (
              <Button variant="ghost" disabled={!dirty || save.isPending} onClick={() => setP(initial)}>
                Reset
              </Button>
            )}
            <Button variant="primary" disabled={(!dirty && !isNew) || !p.destination} loading={save.isPending} onClick={() => save.mutate()}>
              {isNew ? 'Turn on backups' : 'Save plan'}
            </Button>
          </>
        )
      }
    >
      <div className="stack" style={{ ['--gap' as string]: '18px' }}>
        {save.isError && (
          <Callout tone="danger" icon={IconWarning} title="Could not save">
            {errorMessage(save.error)}
          </Callout>
        )}
        {!isNew && <Switch checked={p.enabled} disabled={!canManage} onChange={(v) => setP({ ...p, enabled: v })} label="Back up on a schedule" description="Pause to stop scheduled backups; you can still back up by hand." />}
        <div className="form-grid">
          <Field label="Destination">
            <Select value={p.destination} disabled={!canManage} onChange={(e) => setP({ ...p, destination: e.target.value })}>
              {!p.destination && <option value="">Choose…</option>}
              {data.destinations.map((d) => (
                <option key={d.id} value={d.id} disabled={!d.ready}>
                  {d.name}
                  {!d.ready ? ' (not connected)' : ''}
                </option>
              ))}
            </Select>
          </Field>
          {p.everyHours >= 24 && (
            <Field label="At" hint="Server time is UTC.">
              <Select value={p.hour} disabled={!canManage} onChange={(e) => setP({ ...p, hour: Number(e.target.value) })} className="input--narrow">
                {Array.from({ length: 24 }, (_, h) => (
                  <option key={h} value={h}>
                    {String(h).padStart(2, '0')}:00
                  </option>
                ))}
              </Select>
            </Field>
          )}
        </div>
        <div className="field">
          <span className="field__label">How often</span>
          <Segmented
            label="How often"
            value={(EVERY.find((e) => Number(e.key) === p.everyHours)?.key ?? '24') as (typeof EVERY)[number]['key']}
            onChange={(k) => canManage && setP({ ...p, everyHours: Number(k) })}
            options={EVERY.map((e) => ({ key: e.key, label: e.label }))}
          />
        </div>
        <div className="field">
          <span className="field__label">Keep</span>
          <div className="row" style={{ ['--gap' as string]: '12px' }}>
            {(['last', 'daily', 'weekly', 'monthly'] as const).map((k) => (
              <label key={k} className="row" style={{ ['--gap' as string]: '6px', fontSize: 13.5 }}>
                <Input type="number" min={0} max={1000} value={p.retention[k] ?? 0} disabled={!canManage} onChange={(e) => setR(k, e.target.value)} style={{ width: 72 }} />
                {k === 'last' ? 'latest' : k}
              </label>
            ))}
          </div>
          <span className="field__hint">Older backups are removed after each backup. The newest one is always kept.</span>
        </div>
        {app && (
          <Callout icon={IconInfo} title={`Detected: ${app.name}`}>
            {app.dump ? (
              <>
                A consistent dump is taken while the database keeps running
                {app.excluded?.length ? <> (volume <span className="mono">{app.excluded.join(', ')}</span> is covered by the dump instead of copied)</> : null}. On restore
                the database starts fresh and the dump is imported.
              </>
            ) : (
              <>Its data is flushed to disk right before each backup, so the copy is consistent.</>
            )}
          </Callout>
        )}
        {app?.pointInTime && (
          <>
            <Switch
              checked={!!p.pointInTime}
              disabled={!canManage || p.dumps === 'off'}
              onChange={(on) => setP({ ...p, pointInTime: on })}
              label="Restore to any moment"
              description={`Keeps the database's change log between backups (uploaded every two minutes, for ${v?.windowDays || 7} days), so a restore can stop at any moment, not only at a backup. Turning it on restarts the database once.`}
            />
            {data.pointInTime && p.pointInTime && <PointInTimeStatus st={data.pointInTime} />}
          </>
        )}
        <Switch
          checked={p.verify}
          disabled={!canManage}
          onChange={(v) => setP({ ...p, verify: v })}
          label="Test the restore every week"
          description="Downloads the latest backup into a scratch folder and checks every file came back. Needs free disk space the size of the backup."
        />
        <Disclosure summary="Consistency and hooks" hint="For apps Cloudify does not recognise">
          <div className="stack" style={{ ['--gap' as string]: '16px', paddingTop: 8 }}>
            <div className="field">
              <span className="field__label">While backing up</span>
              <Segmented
                label="Mode"
                value={p.mode}
                onChange={(k) => canManage && setP({ ...p, mode: k })}
                options={[
                  { key: 'live', label: 'Keep running' },
                  { key: 'stop', label: 'Stop the pod' },
                ]}
              />
              <span className="field__hint">
                {p.mode === 'stop'
                  ? 'The pod is stopped for the duration of the backup and started again after, so files cannot change mid-copy.'
                  : 'Files are copied while the pod runs. Fine for most apps; use hooks or “stop” for apps that write constantly.'}
              </span>
            </div>
            {app?.dump && (
              <Switch checked={p.dumps === 'auto'} disabled={!canManage} onChange={(v) => setP({ ...p, dumps: v ? 'auto' : 'off' })} label="Take database dumps" description="Turn off to copy the database files as they are." />
            )}
            <Field label="Before the backup" optional hint="Runs inside the pod with /bin/sh. A failure cancels the backup.">
              <Textarea className="input--mono" rows={2} value={p.preHook ?? ''} disabled={!canManage} onChange={(e) => setP({ ...p, preHook: e.target.value })} placeholder="php artisan down" />
            </Field>
            <Field label="After the backup" optional>
              <Textarea className="input--mono" rows={2} value={p.postHook ?? ''} disabled={!canManage} onChange={(e) => setP({ ...p, postHook: e.target.value })} placeholder="php artisan up" />
            </Field>
          </div>
        </Disclosure>
      </div>
      {confirmNode}
    </Panel>
  )
}

function PointInTimeStatus({ st }: { st: PointInTime }) {
  if (st.error) {
    return (
      <Callout tone="warning" icon={IconWarning} title="The change log is not being kept">
        {st.error}
      </Callout>
    )
  }
  if (!st.active) return <p className="muted" style={{ fontSize: 13 }}>{st.message ? `Turning on: ${st.message}.` : 'Turning on…'}</p>
  return (
    <p className="muted" style={{ fontSize: 13 }}>
      Change log uploaded {st.shippedAt ? relativeTime(st.shippedAt).toLowerCase() : 'soon'}. Any moment after the first backup since{' '}
      {st.activeSince ? formatDateTime(st.activeSince) : 'now'} can be restored.
    </p>
  )
}

/** "2026-12-07T15:04" in local time, for a datetime-local input. */
function localInput(d: Date) {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`
}

function RestoreDialog({
  pod,
  snapshot,
  snapshots,
  pitr,
  onClose,
}: {
  pod: Pod
  snapshot: BackupSnapshot
  snapshots: BackupSnapshot[]
  pitr?: PointInTime
  onClose: () => void
}) {
  const [from, setFrom] = useState<'backup' | 'moment'>(pitr ? 'moment' : 'backup')
  const [moment, setMoment] = useState(() => localInput(new Date(Date.now() - 10 * 60_000)))
  const qc = useQueryClient()
  const toast = useToast()
  const authz = useAuthz()
  const nodes = useNodes(authz.can('nodes.view'))
  const [snapId, setSnapId] = useState(snapshot.id)
  const [mode, setMode] = useState<'replace' | 'copy'>('replace')
  const [as, setAs] = useState(`${pod.name}-restored`)
  const [node, setNode] = useState('')
  const [typed, setTyped] = useState('')
  const snap = snapshots.find((s) => s.id === snapId) ?? snapshot
  const ok = mode === 'copy' ? as.trim() !== '' && as.trim() !== pod.name : typed.trim() === pod.name
  const restore = useMutation({
    mutationFn: () =>
      api(`${podPath(pod.name)}/backup/restore`, {
        method: 'POST',
        body:
          from === 'moment'
            ? { targetTime: new Date(moment).toISOString(), as: mode === 'copy' ? as.trim() : '', node }
            : { snapshot: snap.id, as: mode === 'copy' ? as.trim() : '', node },
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: bk.pod(pod.name) })
      toast.success('Restore started', mode === 'copy' ? `${as.trim()} is being created.` : `${pod.name} is stopped and restored.`)
      onClose()
    },
  })
  return (
    <Dialog
      open
      wide
      onClose={() => !restore.isPending && onClose()}
      dismissible={!restore.isPending}
      title={`Restore ${pod.name}`}
      description="Downloads the backup and recreates the pod from it: volumes, settings, pod secrets, and the database dump if there is one."
      onSubmit={() => ok && restore.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={restore.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant={mode === 'copy' ? 'primary' : 'danger'} icon={IconRestart} disabled={!ok} loading={restore.isPending}>
            {mode === 'copy' ? 'Restore as new pod' : 'Replace and restore'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {restore.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(restore.error)}
          </Callout>
        )}
        {pitr && (
          <div className="field">
            <span className="field__label">Restore from</span>
            <Segmented
              label="Restore from"
              value={from}
              onChange={setFrom}
              options={[
                { key: 'moment', label: 'A moment' },
                { key: 'backup', label: 'A backup' },
              ]}
            />
          </div>
        )}
        {from === 'moment' ? (
          <Field
            label="Moment"
            hint={`Your local time. The database comes back exactly as it was then${pitr?.shippedAt ? `; the change log reaches ${formatDateTime(pitr.shippedAt)}` : ''}.`}
          >
            <Input type="datetime-local" value={moment} onChange={(e) => setMoment(e.target.value)} />
          </Field>
        ) : (
          <Field label="Backup">
            <Select value={snapId} onChange={(e) => setSnapId(e.target.value)}>
              {snapshots.map((s) => (
                <option key={s.id} value={s.id}>
                  {formatDateTime(s.time)} ({formatBytes(s.size ?? 0)})
                </option>
              ))}
            </Select>
          </Field>
        )}
        <div className="field">
          <span className="field__label">Restore</span>
          <Segmented
            label="Restore mode"
            value={mode}
            onChange={setMode}
            options={[
              { key: 'replace', label: `Into ${pod.name}` },
              { key: 'copy', label: 'As a new pod' },
            ]}
          />
        </div>
        {mode === 'copy' && (
          <Field label="New pod name" hint="Handy for checking a backup or pulling out a single file without touching the running pod.">
            <Input mono value={as} onChange={(e) => setAs(e.target.value.toLowerCase())} />
          </Field>
        )}
        {nodes.data && nodes.data.length > 1 && (
          <Field label="Server" hint="Restore onto another server, for example when this pod’s server is gone.">
            <Select value={node} onChange={(e) => setNode(e.target.value)}>
              <option value="">{mode === 'copy' ? 'Same server as the pod' : 'The pod’s server (if online)'}</option>
              {nodes.data.map((n) => (
                <option key={n.id} value={n.id} disabled={!n.online}>
                  {n.name}
                  {n.id === pod.node ? ' (current)' : ''}
                  {!n.online ? ' (offline)' : ''}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {mode === 'replace' && (
          <>
            <Callout tone="warning" icon={IconWarning}>
              The pod is stopped and its data replaced with{' '}
              {from === 'moment' ? `the database as it was at ${moment ? formatDateTime(new Date(moment).toISOString()) : '…'}` : `the backup from ${relativeTime(snap.time).toLowerCase()}`}.
              Changes since then are lost.
            </Callout>
            <Field label={<>Type <span className="mono">{pod.name}</span> to confirm</>}>
              <Input mono autoComplete="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} />
            </Field>
          </>
        )}
      </div>
    </Dialog>
  )
}

