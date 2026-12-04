import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Disclosure, Field, Input, Panel, Segmented, Switch, useToast } from '../../components'
import { IconHealth, IconSave, IconWarning } from '../../icons'
import { api } from '../../lib/api'
import { relativeTime } from '../../lib/format'
import { podPath, podToSpec, wk } from '../../lib/pods'
import type { HealthCheck, Pod } from '../../lib/workloads'

type Kind = 'off' | 'http' | 'tcp' | 'command'

const KINDS: { key: Kind; label: string }[] = [
  { key: 'off', label: 'Off' },
  { key: 'http', label: 'HTTP' },
  { key: 'tcp', label: 'TCP port' },
  { key: 'command', label: 'Command' },
]

const HINT: Record<Kind, string> = {
  off: 'Without a check, Cloudify only notices when the process exits. An app that hangs or stops answering keeps running.',
  http: 'Healthy when a GET request returns a 2xx or 3xx status. Use a cheap endpoint such as /healthz.',
  tcp: 'Healthy when the port accepts a connection. Good for game servers and databases.',
  command: 'Runs inside the pod with /bin/sh; healthy when it exits with 0, e.g. pg_isready or redis-cli ping.',
}

export function HealthPanel({ pod, canManage }: { pod: Pod; canManage: boolean }) {
  const qc = useQueryClient()
  const toast = useToast()
  const cur = pod.healthCheck
  const firstPort = pod.ports?.find((p) => (p.protocol ?? 'tcp') === 'tcp')?.port
  const initial: HealthCheck = cur
    ? { ...cur }
    : {
        type: '',
        port: firstPort,
        path: '/',
        intervalSeconds: 15,
        timeoutSeconds: 5,
        failures: 3,
        graceSeconds: 60,
        restart: true,
      }
  const [h, setH] = useState<HealthCheck>(initial)
  const [busy, setBusy] = useState(false)
  const kind: Kind = h.type === '' ? 'off' : h.type
  const dirty = JSON.stringify(h) !== JSON.stringify(initial)
  const num = (k: keyof HealthCheck, v: string) => setH({ ...h, [k]: v === '' ? undefined : Math.max(0, Number(v) || 0) })
  const invalid =
    (kind === 'http' || kind === 'tcp') && !(h.port && h.port > 0 && h.port < 65536)
      ? 'Choose the port the app listens on.'
      : kind === 'command' && !h.command?.trim()
        ? 'Enter a command.'
        : kind === 'http' && h.path && !h.path.startsWith('/')
          ? 'The path starts with /.'
          : ''

  const save = async () => {
    setBusy(true)
    try {
      const healthCheck: HealthCheck = kind === 'off' ? { type: '' } : { ...h, command: h.command?.trim() }
      const r = await api<{ pod: Pod }>(podPath(pod.name), {
        method: 'PATCH',
        body: { ...podToSpec(pod), healthCheck },
      })
      qc.setQueryData(wk.pod(pod.name), r.pod)
      qc.invalidateQueries({ queryKey: wk.pods, exact: true })
      toast.success(
        kind === 'off' ? 'Health check removed' : 'Health check saved',
        kind === 'off' ? undefined : 'The pod keeps running. Checks start after the grace period.',
      )
    } catch (e) {
      toast.error(e, 'Could not save the health check')
    } finally {
      setBusy(false)
    }
  }

  const state = pod.health
  return (
    <Panel
      title="Health check"
      description="Cloudify checks that the app answers, marks the pod unhealthy when it stops, notifies you and restarts it."
      actions={state && cur && <HealthBadge pod={pod} />}
      footer={
        canManage && (
          <>
            <Button variant="ghost" disabled={!dirty || busy} onClick={() => setH(initial)}>
              Reset
            </Button>
            <Button variant="primary" icon={IconSave} disabled={!dirty || !!invalid} loading={busy} onClick={save}>
              Save check
            </Button>
          </>
        )
      }
    >
      <div className="stack" style={{ ['--gap' as string]: '16px' }}>
        {state?.status === 'unhealthy' && cur && (
          <Callout tone="danger" icon={IconWarning} title={`Unhealthy since ${relativeTime(state.since).toLowerCase()}`}>
            {state.message}
            {!!state.restarts && (
              <>
                {' '}
                Restarted {state.restarts} time{state.restarts === 1 ? '' : 's'} by the check.
              </>
            )}
          </Callout>
        )}
        <div className="field">
          <span className="field__label">Check</span>
          <Segmented label="Check type" value={kind} onChange={(k) => canManage && setH({ ...h, type: k === 'off' ? '' : k })} options={KINDS} />
          <span className="field__hint">{HINT[kind]}</span>
        </div>
        {(kind === 'http' || kind === 'tcp') && (
          <div className="form-grid">
            <Field label="Port" error={invalid && invalid.includes('port') ? invalid : undefined}>
              <Input
                type="number"
                min={1}
                max={65535}
                value={h.port ?? ''}
                disabled={!canManage}
                onChange={(e) => num('port', e.target.value)}
                className="input--narrow"
              />
            </Field>
            {kind === 'http' && (
              <Field label="Path">
                <Input mono value={h.path ?? '/'} disabled={!canManage} onChange={(e) => setH({ ...h, path: e.target.value })} placeholder="/healthz" />
              </Field>
            )}
          </div>
        )}
        {kind === 'command' && (
          <Field label="Command">
            <Input
              mono
              value={h.command ?? ''}
              disabled={!canManage}
              onChange={(e) => setH({ ...h, command: e.target.value })}
              placeholder="pg_isready -U postgres"
            />
          </Field>
        )}
        {kind !== 'off' && (
          <>
            <Switch
              checked={h.restart !== false}
              disabled={!canManage}
              onChange={(v) => setH({ ...h, restart: v })}
              label="Restart the pod when it is unhealthy"
              description="After 5 restarts in 30 minutes without recovering, Cloudify stops restarting and alerts you instead."
            />
            <Disclosure
              summary="Timing"
              hint={`Every ${h.intervalSeconds ?? 15} s, unhealthy after ${h.failures ?? 3} failures, ${h.graceSeconds ?? 60} s grace after a start`}
            >
              <div className="form-grid" style={{ paddingTop: 8 }}>
                <Field label="Check every (seconds)">
                  <Input
                    type="number"
                    min={2}
                    max={3600}
                    value={h.intervalSeconds ?? ''}
                    disabled={!canManage}
                    onChange={(e) => num('intervalSeconds', e.target.value)}
                    className="input--narrow"
                  />
                </Field>
                <Field label="Timeout (seconds)">
                  <Input
                    type="number"
                    min={1}
                    max={120}
                    value={h.timeoutSeconds ?? ''}
                    disabled={!canManage}
                    onChange={(e) => num('timeoutSeconds', e.target.value)}
                    className="input--narrow"
                  />
                </Field>
                <Field label="Failures in a row" hint="Before the pod counts as unhealthy.">
                  <Input
                    type="number"
                    min={1}
                    max={100}
                    value={h.failures ?? ''}
                    disabled={!canManage}
                    onChange={(e) => num('failures', e.target.value)}
                    className="input--narrow"
                  />
                </Field>
                <Field label="Grace after start (seconds)" hint="For apps that take a while to start, like game servers.">
                  <Input
                    type="number"
                    min={0}
                    max={3600}
                    value={h.graceSeconds ?? ''}
                    disabled={!canManage}
                    onChange={(e) => num('graceSeconds', e.target.value)}
                    className="input--narrow"
                  />
                </Field>
              </div>
            </Disclosure>
          </>
        )}
        {invalid && dirty && <div className="field__error">{invalid}</div>}
      </div>
    </Panel>
  )
}

export function HealthBadge({ pod }: { pod: Pod }) {
  const s = pod.health
  if (!pod.healthCheck || !s) return null
  const tone = s.status === 'healthy' ? 'success' : s.status === 'unhealthy' ? 'danger' : 'accent'
  const label = s.status === 'healthy' ? 'Healthy' : s.status === 'unhealthy' ? 'Unhealthy' : 'Checking'
  const title =
    s.status === 'healthy'
      ? `Passing since ${relativeTime(s.since).toLowerCase()}`
      : s.status === 'unhealthy'
        ? s.message
        : 'Waiting for the first passing check'
  return (
    <span title={title}>
      <Badge tone={tone}>
        <IconHealth size={13} /> {label}
      </Badge>
    </span>
  )
}
