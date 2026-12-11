import { lazy, Suspense, useEffect, useState } from 'react'
import { Link, useLocation, useNavigate, useParams, useSearchParams } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  PageHeader,
  Panel,
  SkeletonText,
  Tabs,
  useToast,
  type TabItem,
} from '../components'
import { IconMore, IconPlay, IconRestart, IconRoute, IconStop, IconTrash, IconUserAdd, IconWarning } from '../icons'
import { api, ApiError, errorMessage } from '../lib/api'
import { podPath, useNodes, usePod, usePodAction, wk } from '../lib/pods'
import { useAuthz } from '../lib/session'
import type { EndpointHint, Pod } from '../lib/workloads'
import { IsolationBadge, PhaseBadge, PodGlyph } from '../features/pods/bits'
import { OverviewTab } from '../features/pods/OverviewTab'
import { LogsTab } from '../features/pods/LogsTab'
import { FilesTab } from '../features/pods/FilesTab'
import { SettingsTab } from '../features/pods/SettingsTab'
import { EndpointsPanel } from '../features/endpoints/EndpointsPanel'
import { SecretsPanel } from '../features/secrets/SecretsPanel'
import { SnapshotsTab } from '../features/pods/SnapshotsTab'
import { PodBackupsTab } from '../features/backups/PodBackupsTab'
import { ScheduleTab } from '../features/pods/ScheduleTab'
import { ShareDialog } from '../features/pods/ShareDialog'
import { MoveDialog, usePodMove } from '../features/pods/MoveDialog'

const TerminalTab = lazy(() => import('../features/pods/TerminalTab'))

type TabKey = 'overview' | 'terminal' | 'files' | 'logs' | 'endpoints' | 'secrets' | 'snapshots' | 'backups' | 'schedule' | 'settings'
const TAB_KEYS: TabKey[] = ['overview', 'terminal', 'files', 'logs', 'endpoints', 'secrets', 'snapshots', 'backups', 'schedule', 'settings']

export interface DeployedState {
  deployed?: boolean
  suggestedEndpoints?: EndpointHint[] | null
  notes?: string
}

export function PodDetail() {
  const { id = '' } = useParams()
  const q = usePod(id)
  const back = { to: '/pods', label: 'Pods' }

  if (q.isPending)
    return (
      <>
        <PageHeader title={id} back={back} />
        <Panel padded>
          <SkeletonText lines={4} />
        </Panel>
      </>
    )
  if (q.isError && !q.data)
    return (
      <>
        <PageHeader title={id} back={back} />
        <Panel>
          <EmptyState
            icon={IconWarning}
            title={q.error instanceof ApiError && (q.error.status === 404 || q.error.status === 403) ? 'Pod not found' : 'Could not load this pod'}
            description={
              q.error instanceof ApiError && (q.error.status === 404 || q.error.status === 403)
                ? 'It may have been deleted, or you no longer have access to it.'
                : errorMessage(q.error)
            }
          />
        </Panel>
      </>
    )
  return <PodView pod={q.data} />
}

function PodView({ pod }: { pod: Pod }) {
  const authz = useAuthz()
  const res = `pod:${pod.name}`
  const [params, setParams] = useSearchParams()
  const location = useLocation()
  const navigate = useNavigate()
  const toast = useToast()
  const action = usePodAction()
  const [deleting, setDeleting] = useState(false)
  const [deployed] = useState<DeployedState | null>(() => (location.state as DeployedState | null) ?? null)
  // Keep the terminal session alive while hopping between tabs.
  const [terminalOpened, setTerminalOpened] = useState(false)

  const can = {
    manage: authz.can('pods.manage', res),
    power: authz.can('pods.manage', res) || authz.can('pods.power', res),
    del: authz.can('pods.delete', res),
    terminal: authz.can('pods.terminal', res),
    files: authz.can('pods.files.read', res),
    logs: authz.can('pods.logs', res),
    endpoints: authz.can('endpoints.view', res),
    secrets: authz.can('secrets.view', res),
    share: authz.can('invites.manage') || authz.can('users.manage'),
  }
  const [sharing, setSharing] = useState(false)
  const [moving, setMoving] = useState(false)
  const nodes = useNodes(authz.can('nodes.view'))
  const canMove = can.manage && (nodes.data?.length ?? 0) > 1
  const lastMove = usePodMove(pod.name)
  const activeMove = lastMove.data?.state === 'running' ? lastMove.data : null

  const items: TabItem<TabKey>[] = [
    { key: 'overview', label: 'Overview' },
    { key: 'terminal', label: 'Terminal', hidden: !can.terminal },
    { key: 'files', label: 'Files', hidden: !can.files },
    { key: 'logs', label: 'Logs', hidden: !can.logs },
    { key: 'endpoints', label: 'Endpoints', hidden: !can.endpoints },
    { key: 'secrets', label: 'Secrets', hidden: !can.secrets },
    { key: 'snapshots', label: 'Snapshots' },
    { key: 'backups', label: 'Backups' },
    { key: 'schedule', label: 'Schedule' },
    { key: 'settings', label: 'Settings', hidden: !can.manage },
  ]
  const raw = params.get('tab') as TabKey | null
  const tab: TabKey = raw && TAB_KEYS.includes(raw) && !items.find((t) => t.key === raw)?.hidden ? raw : 'overview'
  const setTab = (k: TabKey) => setParams(k === 'overview' ? {} : { tab: k }, { replace: true })

  useEffect(() => {
    if (tab === 'terminal') setTerminalOpened(true)
  }, [tab])

  const run = (a: 'start' | 'stop' | 'restart') =>
    action.mutate(
      { id: pod.name, action: a },
      {
        onSuccess: () => toast.success(a === 'start' ? 'Starting' : a === 'stop' ? 'Stopping' : 'Restarting', pod.name),
        onError: (e) => toast.error(e, `Could not ${a} ${pod.name}`),
      },
    )

  const stopped = pod.desired === 'stopped'
  const busy = action.isPending ? action.variables?.action : undefined

  return (
    <>
      <PageHeader
        back={{ to: '/pods', label: 'Pods' }}
        title={
          <span className="pod-title">
            <PodGlyph pod={pod} size={44} />
            <span style={{ minWidth: 0 }}>
              <span className="pod-title__name">
                <span className="truncate">{pod.name}</span>
                <PhaseBadge pod={pod} large />
                {pod.players && !pod.players.error && (
                  <span title={pod.players.names?.length ? pod.players.names.join(', ') : pod.players.name}>
                    <Badge tone="accent">
                      {pod.players.online}/{pod.players.max} players
                    </Badge>
                  </span>
                )}
              </span>
              <span className="pod-title__meta">
                <span>{pod.nodeName || pod.node}</span>
                <IsolationBadge isolation={pod.isolation} />
                <span className="mono truncate">{pod.image}</span>
              </span>
            </span>
          </span>
        }
        actions={
          (can.power || can.del || can.share) && (
            <>
              {can.share && (
                <Button icon={IconUserAdd} onClick={() => setSharing(true)}>
                  Share
                </Button>
              )}
              {can.power &&
                (stopped ? (
                  <Button variant="primary" icon={IconPlay} loading={busy === 'start'} onClick={() => run('start')}>
                    Start
                  </Button>
                ) : (
                  <>
                    <Button icon={IconRestart} loading={busy === 'restart'} onClick={() => run('restart')}>
                      Restart
                    </Button>
                    <Button icon={IconStop} loading={busy === 'stop'} onClick={() => run('stop')}>
                      Stop
                    </Button>
                  </>
                ))}
              {(can.del || canMove || (can.manage && !!pod.install)) && (
                <Menu
                  trigger={(t) => <Button {...t} iconOnly icon={IconMore} aria-label="More actions" />}
                  items={[
                    { label: 'Move to another server…', icon: IconRoute, onSelect: () => setMoving(true), hidden: !canMove || !!activeMove },
                    {
                      label: 'Run the install again',
                      icon: IconRestart,
                      hidden: !can.manage || !pod.install,
                      onSelect: async () => {
                        if (!window.confirm('Run the install script again? It may overwrite server files; the pod restarts.')) return
                        try {
                          await api(`${podPath(pod.name)}/reinstall`, { method: 'POST' })
                          toast.success('Installing again', 'Follow it in the Logs tab.')
                        } catch (e) {
                          toast.error(e, 'Could not reinstall')
                        }
                      },
                    },
                    { label: 'Delete pod', icon: IconTrash, danger: true, onSelect: () => setDeleting(true), hidden: !can.del },
                  ]}
                />
              )}
            </>
          )
        }
      />

      {pod.replicaOf && (
        <Callout tone="accent" icon={IconWarning} className="mb-16" title={`A copy of ${pod.replicaOf}`}>
          Cloudify runs it so {pod.replicaOf} can serve from several servers. Change{' '}
          <Link to={podPath(pod.replicaOf)}>{pod.replicaOf}</Link> instead; its copies follow, one at a time.
        </Callout>
      )}
      {activeMove && (
        <Callout tone="accent" icon={IconRoute} className="mb-16" title={`Moving to ${nodes.data?.find((n) => n.id === activeMove.to)?.name ?? 'another server'}`}>
          {activeMove.step ? activeMove.step.charAt(0).toUpperCase() + activeMove.step.slice(1) : 'Starting'}…
          {activeMove.pods.length > 1 && <> Moving together: {activeMove.pods.join(', ')}.</>}
        </Callout>
      )}
      {pod.status.message && (pod.status.phase === 'failed' || pod.status.phase === 'unknown' || pod.status.phase === 'exited') && (
        <Callout tone={pod.status.phase === 'failed' ? 'danger' : 'warning'} icon={IconWarning} className="mb-16" title={problemTitle(pod)}>
          <span className="mono" style={{ fontSize: 12.5 }}>
            {pod.status.message}
          </span>
        </Callout>
      )}

      <Tabs label="Pod sections" items={items} value={tab} onChange={setTab} />
      <div className={tab === 'terminal' || tab === 'files' || tab === 'logs' ? 'tab-panel tab-panel--tool' : 'tab-panel'} role="tabpanel">
        {tab === 'overview' && <OverviewTab pod={pod} deployed={deployed} onTab={setTab} />}
        {terminalOpened && can.terminal && (
          <div hidden={tab !== 'terminal'}>
            <Suspense fallback={<Panel padded><SkeletonText lines={3} /></Panel>}>
              <TerminalTab pod={pod} visible={tab === 'terminal'} />
            </Suspense>
          </div>
        )}
        {tab === 'files' && <FilesTab pod={pod} />}
        {tab === 'logs' && <LogsTab pod={pod} />}
        {tab === 'endpoints' && <EndpointsPanel pod={pod} />}
        {tab === 'secrets' && <SecretsPanel pod={pod} />}
        {tab === 'snapshots' && <SnapshotsTab pod={pod} />}
        {tab === 'backups' && <PodBackupsTab pod={pod} />}
        {tab === 'schedule' && <ScheduleTab pod={pod} />}
        {tab === 'settings' && <SettingsTab pod={pod} />}
      </div>

      {sharing && <ShareDialog pod={pod} open onClose={() => setSharing(false)} />}
      {moving && nodes.data && <MoveDialog pod={pod} nodes={nodes.data} onClose={() => setMoving(false)} />}
      <DeletePodDialog
        pod={pod}
        open={deleting}
        onClose={() => setDeleting(false)}
        onDeleted={() => navigate('/pods', { replace: true })}
      />
    </>
  )
}

function problemTitle(pod: Pod): string {
  switch (pod.status.phase) {
    case 'failed':
      return 'This pod could not start'
    case 'unknown':
      return 'The server running this pod is not responding'
    default:
      return 'This pod stopped on its own'
  }
}

function DeletePodDialog({ pod, open, onClose, onDeleted }: { pod: Pod; open: boolean; onClose: () => void; onDeleted: () => void }) {
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const toast = useToast()
  const ok = typed.trim() === pod.name
  const close = () => {
    if (busy) return
    setTyped('')
    onClose()
  }
  return (
    <Dialog
      open={open}
      onClose={close}
      dismissible={!busy}
      title={`Delete ${pod.name}?`}
      description="The pod is stopped and removed. Its volumes and everything in them are deleted from the server. This can’t be undone."
      onSubmit={async () => {
        if (!ok) return
        setBusy(true)
        try {
          await api(podPath(pod.name), { method: 'DELETE' })
          qc.removeQueries({ queryKey: wk.pod(pod.name) })
          qc.invalidateQueries({ queryKey: wk.pods })
          toast.success('Pod deleted', pod.name)
          setTyped('')
          onDeleted()
        } catch (e) {
          toast.error(e, 'Could not delete the pod')
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={close} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="danger" icon={IconTrash} disabled={!ok} loading={busy}>
            Delete pod
          </Button>
        </>
      }
    >
      <Field label={<>Type <span className="mono">{pod.name}</span> to confirm</>}>
        <Input mono autoFocus autoComplete="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} />
      </Field>
    </Dialog>
  )
}
