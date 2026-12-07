import { MetricsPanel } from '../metrics/MetricsPanel'
import { HealthBadge } from './HealthPanel'
import { useState } from 'react'
import { Badge, Button, Callout, CopyButton, Disclosure, EmptyState, Panel } from '../../components'
import { IconActivity, IconCommand, IconLogs, IconEndpoints, IconFolder, IconInfo } from '../../icons'
import { formatDateTime, relativeTime } from '../../lib/format'
import { formatBytes, formatCPU, formatMB, ISOLATION, uptime, useEndpoints, useTemplates } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import type { EndpointHint, Pod } from '../../lib/workloads'
import type { DeployedState } from '../../pages/PodDetail'
import { Notes, Sparkline, usePodStats } from './bits'
import { prettyOption } from './SpecForm'
import { EndpointDialog, EndpointStatus, endpointAddress } from '../endpoints/EndpointsPanel'
import { ImageUpdateCallout, ImageUpdatesPanel } from './ImageUpdates'

type TabKey = 'overview' | 'terminal' | 'files' | 'logs' | 'endpoints' | 'secrets' | 'settings'

export function OverviewTab({ pod, deployed, onTab }: { pod: Pod; deployed: DeployedState | null; onTab: (k: TabKey) => void }) {
  const authz = useAuthz()
  const res = `pod:${pod.name}`
  const canEndpoints = authz.can('endpoints.view', res)
  const canManageEndpoints = authz.can('endpoints.manage', res)
  const endpoints = useEndpoints(pod.name, canEndpoints)
  const [hint, setHint] = useState<EndpointHint | null>(null)
  const [dismissed, setDismissed] = useState(false)
  const running = pod.status.phase === 'running'
  const eps = endpoints.data?.endpoints ?? []
  const suggestions = (deployed?.suggestedEndpoints ?? []).filter((h) => !eps.some((e) => e.port === h.port))

  const shortcuts = [
    authz.can('pods.terminal', res) && { key: 'terminal' as const, label: 'Open terminal', icon: IconCommand },
    authz.can('pods.files.read', res) && { key: 'files' as const, label: 'Browse files', icon: IconFolder },
    authz.can('pods.logs', res) && { key: 'logs' as const, label: 'Follow logs', icon: IconLogs },
  ].filter(Boolean) as { key: TabKey; label: string; icon: typeof IconCommand }[]

  return (
    <div className="stack">
      {deployed?.deployed && !dismissed && (
        <Callout tone="accent" icon={IconInfo} title="Deployed. The server is pulling the image and starting the pod.">
          <div className="stack" style={{ ['--gap' as string]: '10px', marginTop: 4 }}>
            {deployed.notes && <Notes text={deployed.notes} />}
            {suggestions.length > 0 && canManageEndpoints && !endpoints.data?.unavailable && (
              <div className="row">
                {suggestions.map((h) => (
                  <Button key={`${h.protocol}${h.port}`} size="sm" variant="primary" icon={IconEndpoints} onClick={() => setHint(h)}>
                    Publish {h.label ? h.label.toLowerCase() : 'port'} ({h.protocol.toUpperCase()} {h.port})
                  </Button>
                ))}
              </div>
            )}
            <div>
              <button type="button" className="link-btn" onClick={() => setDismissed(true)}>
                Dismiss
              </button>
            </div>
          </div>
        </Callout>
      )}

      <ImageUpdateCallout pod={pod} />

      {shortcuts.length > 0 && (
        <div className="row">
          {shortcuts.map((s) => (
            <Button key={s.key} icon={s.icon} onClick={() => onTab(s.key)}>
              {s.label}
            </Button>
          ))}
        </div>
      )}

      <div className="detail-grid">
        <div className="stack">
          <UsagePanel pod={pod} running={running} />
          <Panel title="Network" description={pod.status.ip ? undefined : 'The pod gets an internal address when it runs.'} flush>
            <ul className="list">
              {pod.status.ip && (
                <li>
                  <div className="list__main">
                    <div className="list__title">Internal address</div>
                    <div className="list__meta">Reachable from other pods and the server itself</div>
                  </div>
                  <span className="row" style={{ flexWrap: 'nowrap', ['--gap' as string]: '4px' }}>
                    <span className="mono">{pod.status.ip}</span>
                    <CopyButton value={pod.status.ip} label="Copy address" />
                  </span>
                </li>
              )}
              {(pod.ports ?? []).map((p) => {
                const pe = eps.filter((e) => e.port === p.port)
                return (
                  <li key={`${p.protocol}${p.port}`}>
                    <div className="list__main">
                      <div className="list__title">
                        {p.name || 'Port'} <span className="mono muted">{p.port}/{p.protocol}</span>
                      </div>
                      <div className="list__meta">
                        {pe.length ? (
                          pe.map((e) => (
                            <span key={e.id} className="row" style={{ ['--gap' as string]: '6px' }}>
                              <span className="mono">{endpointAddress(e)}</span>
                              <EndpointStatus e={e} compact />
                            </span>
                          ))
                        ) : canEndpoints && !endpoints.data?.unavailable ? (
                          'Not published'
                        ) : (
                          'Internal only'
                        )}
                      </div>
                    </div>
                    {canManageEndpoints && !endpoints.data?.unavailable && pe.length === 0 && (
                      <Button size="sm" variant="ghost" icon={IconEndpoints} onClick={() => setHint({ port: p.port, protocol: p.protocol })}>
                        Publish
                      </Button>
                    )}
                  </li>
                )
              })}
              {!pod.status.ip && !(pod.ports ?? []).length && (
                <li>
                  <span className="muted">No ports declared.</span>
                </li>
              )}
            </ul>
          </Panel>
          {pod.template && <TemplatePanel pod={pod} />}
        </div>
        <div className="stack">
          <Panel title="Details">
            <dl className="kv kv--stacked">
              <dt>Server</dt>
              <dd>
                {pod.nodeName || pod.node} {pod.nodeOnline === false && <Badge tone="warning">Offline</Badge>}
              </dd>
              <dt>Isolation</dt>
              <dd>
                {ISOLATION[pod.isolation]?.label} <span className="muted">({ISOLATION[pod.isolation]?.tech})</span>
              </dd>
              <dt>Image</dt>
              <dd className="mono break">{pod.image}</dd>
              <dt>Resources</dt>
              <dd>
                {formatCPU(pod.cpu)}, {pod.memoryMB ? `${formatMB(pod.memoryMB)} memory` : 'no memory cap'}
                {pod.diskGB ? `, ${pod.diskGB} GB disk` : ''}
              </dd>
              <dt>Restart policy</dt>
              <dd>
                {pod.restart === 'always' ? 'Always restart' : pod.restart === 'on-failure' ? 'Restart on failure' : 'Never restart'}
                {pod.status.restarts ? <span className="muted">, restarted {pod.status.restarts}×</span> : null}
              </dd>
              <dt>Health check</dt>
              <dd>
                {pod.healthCheck ? (
                  <span className="row" style={{ ['--gap' as string]: '6px', display: 'inline-flex' }}>
                    {running && <HealthBadge pod={pod} />}
                    <span className="muted">
                      {pod.healthCheck.type === 'http'
                        ? `HTTP :${pod.healthCheck.port}${pod.healthCheck.path ?? '/'}`
                        : pod.healthCheck.type === 'tcp'
                          ? `TCP :${pod.healthCheck.port}`
                          : 'Command'}
                    </span>
                  </span>
                ) : (
                  <button type="button" className="link-btn" onClick={() => onTab('settings')}>
                    Add a health check
                  </button>
                )}
              </dd>
              {pod.status.startedAt && running && (
                <>
                  <dt>Up for</dt>
                  <dd title={formatDateTime(pod.status.startedAt)}>{uptime(pod.status.startedAt)}</dd>
                </>
              )}
              {pod.command?.length ? (
                <>
                  <dt>Command</dt>
                  <dd className="mono break">{pod.command.join(' ')}</dd>
                </>
              ) : null}
              <dt>Created</dt>
              <dd title={formatDateTime(pod.createdAt)}>{relativeTime(pod.createdAt)}</dd>
            </dl>
          </Panel>
          <ImageUpdatesPanel pod={pod} />
          <Panel title="Volumes" description="Persistent folders that survive restarts and updates." flush>
            {(pod.volumes ?? []).length ? (
              <ul className="list">
                {pod.volumes!.map((v) => (
                  <li key={v.name}>
                    <span className="list__icon">
                      <IconFolder size={18} />
                    </span>
                    <div className="list__main">
                      <div className="list__title mono">{v.path}</div>
                      <div className="list__meta">{v.name}</div>
                    </div>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="muted pad-x">No volumes. Files outside volumes are lost when the pod is recreated.</p>
            )}
          </Panel>
          {pod.env && Object.keys(pod.env).length > 0 && (
            <Panel padded>
              <Disclosure summary="Environment" hint={`${Object.keys(pod.env).length} variables`}>
                <dl className="env-list">
                  {Object.entries(pod.env)
                    .sort(([a], [b]) => a.localeCompare(b))
                    .map(([k, v]) => (
                      <div key={k}>
                        <dt>{k}</dt>
                        <dd>{v || <span className="subtle">empty</span>}</dd>
                      </div>
                    ))}
                </dl>
              </Disclosure>
            </Panel>
          )}
        </div>
      </div>
      <MetricsPanel kind="pod" id={pod.name} diskBudgetGB={pod.isolation !== 'vm' ? pod.diskGB : undefined} />
      {hint && <EndpointDialog open onClose={() => setHint(null)} pod={pod} hint={hint} />}
    </div>
  )
}

function UsagePanel({ pod, running }: { pod: Pod; running: boolean }) {
  const { samples, latest } = usePodStats(pod.name, running)
  const cpu = samples.map((s) => s.cpuPct)
  const mem = samples.map((s) => s.mem)
  const lastCpu = cpu.length ? cpu[cpu.length - 1] : undefined
  const limit = latest?.memoryLimit || (pod.memoryMB ? pod.memoryMB * 1024 * 1024 : undefined)
  const cores = pod.cpu || undefined
  return (
    <Panel title="Live usage" actions={running && latest?.pids ? <span className="muted tnum" style={{ fontSize: 13 }}>{latest.pids} processes</span> : undefined}>
      {!running ? (
        <EmptyState compact icon={IconActivity} title="Not running" description="CPU and memory show here while the pod runs." />
      ) : (
        <div className="usage">
          <div className="usage__cell">
            <div className="usage__head">
              <span className="usage__label">CPU</span>
              <span className="usage__value tnum">{lastCpu === undefined ? '…' : `${lastCpu < 10 ? lastCpu.toFixed(1) : Math.round(lastCpu)}%`}</span>
            </div>
            <Sparkline values={cpu} max={cores ? cores * 100 : 100} label="CPU usage over the last few minutes" />
            <div className="usage__foot">{cores ? `of ${formatCPU(cores)}` : '100% is one full core'}</div>
          </div>
          <div className="usage__cell">
            <div className="usage__head">
              <span className="usage__label">Memory</span>
              <span className="usage__value tnum">{latest ? formatBytes(latest.memoryBytes) : '…'}</span>
            </div>
            <Sparkline values={mem} max={limit} label="Memory usage over the last few minutes" />
            <div className="usage__foot">{limit ? `of ${formatBytes(limit)}` : 'No limit set'}</div>
          </div>
        </div>
      )}
    </Panel>
  )
}

function TemplatePanel({ pod }: { pod: Pod }) {
  const templates = useTemplates()
  const t = templates.data?.find((x) => x.id === pod.template)
  const params = pod.templateParams ?? {}
  const shown = (t?.params ?? Object.keys(params).map((k) => ({ key: k, label: k, type: 'string' as const }))).filter((p) => {
    const v = params[p.key]
    return v !== '' && v !== undefined && v !== null && !(Array.isArray(v) && v.length === 0)
  })
  return (
    <Panel title={t ? t.name : pod.template} description="Deployed from a template. Change these settings from the Settings tab.">
      <dl className="kv">
        {shown.map((p) => {
          const v = params[p.key]
          return (
            <div key={p.key} style={{ display: 'contents' }}>
              <dt>{p.label}</dt>
              <dd>
                {Array.isArray(v) ? (
                  <span className="chips">
                    {v.map((x) => (
                      <span key={String(x)} className="chip chip--static">
                        {String(x)}
                      </span>
                    ))}
                  </span>
                ) : typeof v === 'boolean' ? (
                  v ? 'Yes' : 'No'
                ) : p.type === 'enum' ? (
                  prettyOption(String(v))
                ) : (
                  String(v)
                )}
              </dd>
            </div>
          )
        })}
      </dl>
      {t?.notes && <Notes text={t.notes} className="mt-16" />}
    </Panel>
  )
}
