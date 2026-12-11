import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  Select,
  Switch,
  Table,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import { IconAdd, IconClock, IconMore, IconPlay, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { formatDateTime, relativeTime } from '../../lib/format'
import { useAuthz } from '../../lib/session'
import type { Pod } from '../../lib/workloads'

type Action = 'command' | 'console' | 'restart' | 'start' | 'stop' | 'snapshot' | 'backup'

interface Task {
  id: string
  pod: string
  name: string
  cron: string
  action: Action
  actionLabel: string
  command?: string
  timeout?: number
  warn?: string
  warnSeconds?: number
  enabled: boolean
  next?: string
  last?: { at: string; ok: boolean; skipped?: boolean; message?: string; duration: number }
}

interface Run {
  id: string
  trigger: 'schedule' | 'manual'
  startedAt: string
  finishedAt?: string
  running?: boolean
  ok: boolean
  skipped?: boolean
  exitCode?: number
  output?: string
  error?: string
}

const key = (pod: string) => ['schedules', pod] as const

const ACTIONS: { key: Action; label: string; hint: string }[] = [
  { key: 'command', label: 'Run a command', hint: 'A shell command inside the pod, e.g. save the game world or clear a cache.' },
  { key: 'console', label: 'Type a console command', hint: 'Sent to the game server console, e.g. say Vote for us! or save-all.' },
  { key: 'restart', label: 'Restart', hint: 'Restart the pod, e.g. every night.' },
  { key: 'stop', label: 'Stop', hint: 'Stop the pod, e.g. outside opening hours.' },
  { key: 'start', label: 'Start', hint: 'Start the pod again.' },
  { key: 'snapshot', label: 'Take a snapshot', hint: "Snapshot the pod's volumes and copy them to other servers." },
  { key: 'backup', label: 'Back up off-site', hint: "Run the pod's backup plan (set one up in the Backups tab)." },
]

const PRESETS = [
  { key: 'hourly', label: 'Every hour', cron: '0 * * * *' },
  { key: 'daily', label: 'Every day at', cron: '' },
  { key: 'weekly', label: 'Every Monday at', cron: '' },
  { key: 'custom', label: 'Custom (cron)', cron: '' },
] as const
type Preset = (typeof PRESETS)[number]['key']

const zone = Intl.DateTimeFormat().resolvedOptions().timeZone

/** Builds a cron spec in the browser's time zone. */
function buildCron(preset: Preset, time: string, custom: string): string {
  if (preset === 'custom') return custom.trim()
  if (preset === 'hourly') return '0 * * * *'
  const [h, m] = time.split(':').map((x) => Number(x) || 0)
  const tz = zone ? `CRON_TZ=${zone} ` : ''
  return `${tz}${m} ${h} * * ${preset === 'weekly' ? '1' : '*'}`
}

/** Reads a spec back into the form, when it is one the form can build. */
function parseCron(spec: string): { preset: Preset; time: string; custom: string } {
  const body = spec.replace(/^CRON_TZ=\S+\s+/, '')
  if (spec === '0 * * * *') return { preset: 'hourly', time: '04:00', custom: spec }
  const m = /^(\d{1,2}) (\d{1,2}) \* \* (\*|1)$/.exec(body)
  if (m && (spec === body || spec.startsWith(`CRON_TZ=${zone} `))) {
    const time = `${m[2].padStart(2, '0')}:${m[1].padStart(2, '0')}`
    return { preset: m[3] === '1' ? 'weekly' : 'daily', time, custom: spec }
  }
  return { preset: 'custom', time: '04:00', custom: spec }
}

function LastResult({ t }: { t: Task }) {
  if (!t.last) return <span className="muted">Never ran</span>
  const tone = t.last.skipped ? 'neutral' : t.last.ok ? 'success' : 'danger'
  const label = t.last.skipped ? 'Skipped' : t.last.ok ? 'OK' : 'Failed'
  return (
    <span className="row" style={{ ['--gap' as string]: '6px', display: 'inline-flex', minWidth: 0 }} title={t.last.message}>
      <Badge tone={tone}>{label}</Badge>
      <span className="muted">{relativeTime(t.last.at)}</span>
    </span>
  )
}

/** Pod → Schedule: cron-style tasks for this pod. */
export function ScheduleTab({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const res = `pod:${pod.name}`
  const canManage = authz.can('pods.manage', res)
  const canCommand = canManage && authz.can('pods.terminal', res)
  const canHistory = authz.can('pods.logs', res)
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [editing, setEditing] = useState<Task | 'new' | null>(null)
  const [history, setHistory] = useState<Task | null>(null)
  const q = useQuery({
    queryKey: key(pod.name),
    queryFn: () => api<{ schedules: Task[] }>(`/schedules?pod=${encodeURIComponent(pod.name)}`),
    refetchInterval: 15_000,
  })
  const refresh = () => qc.invalidateQueries({ queryKey: key(pod.name) })

  const runNow = async (t: Task) => {
    try {
      await api(`/schedules/${t.id}/run`, { method: 'POST' })
      toast.success(`Started ${t.name}`, canHistory ? 'Open its history to follow the result.' : undefined)
      if (canHistory) setHistory(t)
      setTimeout(refresh, 1500)
    } catch (e) {
      toast.error(e, `Could not start ${t.name}`)
    }
  }
  const toggle = async (t: Task) => {
    try {
      await api(`/schedules/${t.id}`, { method: 'PATCH', body: { enabled: !t.enabled } })
      refresh()
    } catch (e) {
      toast.error(e)
    }
  }
  const remove = (t: Task) =>
    confirm({
      title: `Remove ${t.name}?`,
      description: 'The task stops running. Its history is removed too.',
      confirmLabel: 'Remove task',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/schedules/${t.id}`, { method: 'DELETE' })
        refresh()
      },
    })
  const writable = (t: Task) => canManage && (t.action !== 'command' || canCommand)

  const cols: Column<Task>[] = [
    {
      key: 'name',
      header: 'Task',
      primary: true,
      render: (t) => (
        <div style={{ minWidth: 0 }}>
          <div style={{ fontWeight: 550 }}>
            {t.name} {!t.enabled && <Badge>Off</Badge>}
          </div>
          <div className="muted truncate mono" style={{ fontSize: 12.5 }}>
            {t.action === 'command' || t.action === 'console' ? t.command : t.actionLabel}
          </div>
        </div>
      ),
    },
    {
      key: 'when',
      header: 'Schedule',
      render: (t) => (
        <span className="mono" style={{ fontSize: 12.5 }}>
          {t.cron}
        </span>
      ),
    },
    {
      key: 'next',
      header: 'Next run',
      hideOnMobile: true,
      render: (t) => <span className="muted">{t.next ? formatDateTime(t.next) : '—'}</span>,
    },
    { key: 'last', header: 'Last run', render: (t) => <LastResult t={t} /> },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (t) => (
        <span className="row" style={{ ['--gap' as string]: '4px', display: 'inline-flex' }}>
          {writable(t) && (
            <Button size="sm" variant="ghost" icon={IconPlay} onClick={() => runNow(t)}>
              Run now
            </Button>
          )}
          <Menu
            trigger={(p) => <Button {...p} size="sm" variant="ghost" icon={IconMore} iconOnly aria-label={`More for ${t.name}`} />}
            items={[
              { label: 'History', onSelect: () => setHistory(t), hidden: !canHistory },
              { label: 'Edit', onSelect: () => setEditing(t), hidden: !writable(t) },
              { label: t.enabled ? 'Switch off' : 'Switch on', onSelect: () => toggle(t), hidden: !writable(t) },
              { label: 'Remove', danger: true, onSelect: () => remove(t), hidden: !writable(t) },
            ]}
          />
        </span>
      ),
    },
  ]

  return (
    <div className="stack">
      <Panel
        flush
        title="Scheduled tasks"
        description="Run a command, restart, snapshot or back up this pod on a schedule. The server that runs the pod runs its tasks."
        actions={
          canManage && (
            <Button variant="primary" icon={IconAdd} onClick={() => setEditing('new')}>
              Add task
            </Button>
          )
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load scheduled tasks" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Scheduled tasks"
            columns={cols}
            rows={q.data?.schedules}
            loading={q.isPending}
            rowKey={(t) => t.id}
            empty={
              <EmptyState
                compact
                icon={IconClock}
                title="No scheduled tasks"
                description="For example: save a game world every 30 minutes, restart every night, or snapshot every hour."
              />
            }
          />
        )}
      </Panel>
      {editing && (
        <TaskDialog pod={pod} task={editing === 'new' ? undefined : editing} canCommand={canCommand} onClose={() => setEditing(null)} onSaved={refresh} />
      )}
      {history && <HistoryDialog task={history} onClose={() => setHistory(null)} />}
      {confirmNode}
    </div>
  )
}

function TaskDialog({ pod, task, canCommand, onClose, onSaved }: { pod: Pod; task?: Task; canCommand: boolean; onClose: () => void; onSaved: () => void }) {
  const initial = parseCron(task?.cron ?? '')
  const [name, setName] = useState(task?.name ?? '')
  const [action, setAction] = useState<Action>(task?.action ?? (canCommand ? 'command' : 'restart'))
  const [command, setCommand] = useState(task?.command ?? '')
  const [warn, setWarn] = useState(task?.warn ?? '')
  const [warnSeconds, setWarnSeconds] = useState(String(task?.warnSeconds ?? 60))
  const [timeout, setTimeoutMin] = useState(task?.timeout ? String(Math.round(task.timeout / 60)) : '')
  const [preset, setPreset] = useState<Preset>(task ? initial.preset : 'daily')
  const [time, setTime] = useState(task ? initial.time : '04:00')
  const [custom, setCustom] = useState(task ? initial.custom : '*/30 * * * *')
  const [enabled, setEnabled] = useState(task?.enabled ?? true)
  const cron = buildCron(preset, time, custom)
  const save = useMutation({
    mutationFn: () => {
      const body: Record<string, unknown> = { name: name.trim(), cron, action, enabled }
      if (action === 'command') {
        body.command = command
        body.timeout = timeout ? Number(timeout) * 60 : 0
      }
      if (action === 'console') body.command = command
      if (action === 'restart' || action === 'stop') {
        body.warn = warn.trim()
        body.warnSeconds = Number(warnSeconds) || 0
      }
      return task ? api(`/schedules/${task.id}`, { method: 'PATCH', body }) : api('/schedules', { method: 'POST', body: { ...body, pod: pod.name } })
    },
    onSuccess: () => {
      onSaved()
      onClose()
    },
  })
  const valid = name.trim() !== '' && cron !== '' && ((action !== 'command' && action !== 'console') || command.trim() !== '')
  const hint = ACTIONS.find((a) => a.key === action)?.hint
  return (
    <Dialog
      open
      onClose={() => !save.isPending && onClose()}
      title={task ? `Edit ${task.name}` : 'Add a scheduled task'}
      onSubmit={() => valid && save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={!valid} loading={save.isPending}>
            {task ? 'Save' : 'Add task'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {save.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(save.error)}
          </Callout>
        )}
        <Field label="Name">
          <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="nightly-restart" autoFocus />
        </Field>
        <Field label="What it does" hint={hint}>
          <Select value={action} onChange={(e) => setAction(e.target.value as Action)}>
            {ACTIONS.filter((a) => (a.key !== 'command' || canCommand || action === 'command') && (a.key !== 'console' || pod.console)).map((a) => (
              <option key={a.key} value={a.key}>
                {a.label}
              </option>
            ))}
          </Select>
        </Field>
        {action === 'command' && (
          <>
            <Field label="Command" hint="Runs with /bin/sh -c inside the pod. Output and exit code are kept in the history.">
              <Input mono value={command} onChange={(e) => setCommand(e.target.value)} placeholder="rcon-cli save-all" />
            </Field>
            <Field label="Time limit (minutes)" optional hint="Default 10 minutes.">
              <Input type="number" min={1} max={1440} value={timeout} onChange={(e) => setTimeoutMin(e.target.value)} className="input--narrow" />
            </Field>
          </>
        )}
        {action === 'console' && (
          <Field label="Console command">
            <Input mono value={command} onChange={(e) => setCommand(e.target.value)} placeholder="say Vote for us!" />
          </Field>
        )}
        {(action === 'restart' || action === 'stop') && pod.console && (
          <div className="form-grid">
            <Field label="Warn players first" optional hint="Typed into the console before it happens.">
              <Input mono value={warn} onChange={(e) => setWarn(e.target.value)} placeholder="say Restarting in 1 minute" />
            </Field>
            {warn.trim() && (
              <Field label="Seconds ahead">
                <Input type="number" min={0} max={3600} value={warnSeconds} onChange={(e) => setWarnSeconds(e.target.value)} className="input--narrow" />
              </Field>
            )}
          </div>
        )}
        <Field label="When">
          <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'wrap' }}>
            <Select value={preset} onChange={(e) => setPreset(e.target.value as Preset)}>
              {PRESETS.map((p) => (
                <option key={p.key} value={p.key}>
                  {p.label}
                </option>
              ))}
            </Select>
            {(preset === 'daily' || preset === 'weekly') && (
              <Input type="time" value={time} onChange={(e) => setTime(e.target.value)} className="input--narrow" />
            )}
          </div>
        </Field>
        {preset === 'custom' ? (
          <Field
            label="Cron schedule"
            hint={
              <>
                minute hour day month weekday, or @hourly, @daily, @every 6h. Add <span className="mono">CRON_TZ=Europe/Oslo</span> in front for a time zone;
                without one the server's clock is used.
              </>
            }
          >
            <Input mono value={custom} onChange={(e) => setCustom(e.target.value)} />
          </Field>
        ) : (
          <p className="muted" style={{ margin: 0, fontSize: 12.5 }}>
            {preset === 'hourly' ? 'At minute 0 of every hour.' : `In your time zone (${zone}).`} Stored as <span className="mono">{cron}</span>
          </p>
        )}
        <Switch checked={enabled} onChange={setEnabled} label="On" description="Switched-off tasks keep their settings but do not run." />
      </div>
    </Dialog>
  )
}

function HistoryDialog({ task, onClose }: { task: Task; onClose: () => void }) {
  const [open, setOpen] = useState<string | null>(null)
  const q = useQuery({
    queryKey: ['schedules', 'runs', task.id],
    queryFn: () => api<{ runs: Run[] }>(`/schedules/${task.id}/runs`),
    refetchInterval: (query) => (query.state.data?.runs.some((r) => r.running) ? 2000 : 15_000),
  })
  const runs = q.data?.runs ?? []
  return (
    <Dialog open wide onClose={onClose} title={`History of ${task.name}`} description="The last 50 runs, kept on the server that runs the pod.">
      {q.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(q.error)}
        </Callout>
      ) : runs.length === 0 ? (
        <EmptyState compact icon={IconClock} title={q.isPending ? 'Loading…' : 'No runs yet'} />
      ) : (
        <div className="stack" style={{ ['--gap' as string]: '6px' }}>
          {runs.map((r) => {
            const tone = r.running ? 'accent' : r.skipped ? 'neutral' : r.ok ? 'success' : 'danger'
            const label = r.running ? 'Running' : r.skipped ? 'Skipped' : r.ok ? 'OK' : 'Failed'
            const took = r.finishedAt && !r.running ? `${((new Date(r.finishedAt).getTime() - new Date(r.startedAt).getTime()) / 1000).toFixed(1)} s` : ''
            const detail = [r.error, r.output].filter(Boolean).join('\n')
            return (
              <div key={r.id} className="panel panel--pad" style={{ padding: '8px 12px' }}>
                <button
                  type="button"
                  className="row"
                  style={{
                    ['--gap' as string]: '8px',
                    width: '100%',
                    background: 'none',
                    border: 0,
                    padding: 0,
                    textAlign: 'left',
                    cursor: detail ? 'pointer' : 'default',
                    color: 'inherit',
                  }}
                  onClick={() => detail && setOpen(open === r.id ? null : r.id)}
                  aria-expanded={open === r.id}
                >
                  <Badge tone={tone}>{label}</Badge>
                  <span>{formatDateTime(r.startedAt)}</span>
                  <span className="muted">{r.trigger === 'manual' ? 'run by hand' : 'on schedule'}</span>
                  {r.exitCode !== undefined && r.exitCode !== 0 && <span className="muted">exit code {r.exitCode}</span>}
                  <span className="muted" style={{ marginLeft: 'auto' }}>
                    {took}
                  </span>
                </button>
                {open === r.id && detail && (
                  <pre
                    className="mono"
                    style={{ margin: '8px 0 0', fontSize: 12, whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: 280, overflow: 'auto' }}
                  >
                    {detail}
                  </pre>
                )}
              </div>
            )
          })}
        </div>
      )}
    </Dialog>
  )
}
