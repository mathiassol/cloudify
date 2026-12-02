import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  CopyButton,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  Segmented,
  Select,
  Table,
  useConfirm,
  useToast,
  type Column,
  type Tone,
} from '../../components'
import { IconAdd, IconCloud, IconEndpoints, IconExternal, IconInfo, IconMore, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'
import { podPath, useEndpoints, usePods, useZones, wk } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import type { Endpoint, EndpointHint, EndpointKind, Pod } from '../../lib/workloads'

export function endpointAddress(e: Endpoint): string {
  if (e.kind === 'http') return e.host
  if (e.srv) return e.host
  return `${e.host}:${e.publicPort || e.port}`
}

const STATE: Record<string, { label: string; tone: Tone }> = {
  active: { label: 'Active', tone: 'success' },
  pending: { label: 'Setting up', tone: 'accent' },
  error: { label: 'Error', tone: 'danger' },
  needs_forward: { label: 'Needs port forward', tone: 'warning' },
}

export function EndpointStatus({ e, compact }: { e: Endpoint; compact?: boolean }) {
  const s = STATE[e.status?.state ?? 'pending'] ?? STATE.pending
  return (
    <span className={`phase phase--${s.tone}${compact ? '' : ''}`} title={e.status?.message || undefined}>
      <span className="phase__dot" aria-hidden />
      {s.label}
    </span>
  )
}

/** Calm explanation when the endpoints module isn't available yet. */
export function EndpointsUnavailable() {
  const authz = useAuthz()
  return (
    <EmptyState
      icon={IconCloud}
      title="Endpoints need Cloudflare to be configured"
      description="Endpoints publish pods on your own domain through Cloudflare: websites over a tunnel, game servers through a port on your router. Once Cloudflare is connected you can add them here."
      actions={
        authz.canAny('settings.manage') && (
          <Link to="/settings" className="btn">
            <span className="btn__label">Open settings</span>
          </Link>
        )
      }
    />
  )
}

/** Endpoint list. With `pod`, scoped to that pod (pod detail tab). */
/** `adding`/`onAdding` let a page header own the Add button. */
export function EndpointsPanel({ pod, adding: addingProp, onAdding }: { pod?: Pod; adding?: boolean; onAdding?: (v: boolean) => void }) {
  const authz = useAuthz()
  const q = useEndpoints(pod?.name)
  const pods = usePods({ enabled: !pod, poll: false })
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [addingOwn, setAddingOwn] = useState(false)
  const adding = addingProp ?? addingOwn
  const setAdding = onAdding ?? setAddingOwn
  const canManage = (pod ? authz.can('endpoints.manage', `pod:${pod.name}`) : authz.canAny('endpoints.manage')) && !q.data?.unavailable

  const remove = (e: Endpoint) =>
    confirm({
      title: `Remove ${e.host}?`,
      description: 'The DNS record and routing are removed. The pod keeps running.',
      confirmLabel: 'Remove endpoint',
      onConfirm: async () => {
        await api(`/endpoints/${encodeURIComponent(e.id)}`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: ['endpoints'] })
        toast.success('Endpoint removed', e.host)
      },
    })

  if (q.data?.unavailable && q.data.endpoints.length === 0)
    return (
      <Panel>
        <EndpointsUnavailable />
      </Panel>
    )

  const list = q.data?.endpoints ?? []
  const forwards = list.filter((e) => e.status?.state === 'needs_forward')

  const columns: Column<Endpoint>[] = [
    {
      key: 'host',
      header: 'Address',
      primary: true,
      render: (e) => (
        <div style={{ minWidth: 0 }}>
          <div className="row" style={{ ['--gap' as string]: '6px', flexWrap: 'nowrap' }}>
            {e.kind === 'http' ? (
              <a className="mono endpoint-link truncate" href={`https://${e.host}`} target="_blank" rel="noreferrer">
                {e.host}
                <IconExternal size={14} />
              </a>
            ) : (
              <span className="mono truncate">{endpointAddress(e)}</span>
            )}
            <CopyButton value={endpointAddress(e)} label="Copy address" />
          </div>
          {e.srv && <div className="muted" style={{ fontSize: 12 }}>SRV record <span className="mono">_{e.srv}._{e.kind}</span></div>}
        </div>
      ),
    },
    { key: 'kind', header: 'Type', render: (e) => <Badge>{e.kind.toUpperCase()}</Badge> },
    {
      key: 'target',
      header: 'Goes to',
      hideOnMobile: !!pod,
      render: (e) => (
        <span className="mono" style={{ fontSize: 12.5 }}>
          {pod ? '' : <Link to={podPath(e.pod)} className="list-link">{e.pod}</Link>}
          {pod ? `port ${e.port}` : `:${e.port}`}
        </span>
      ),
    },
    { key: 'status', header: 'Status', render: (e) => <EndpointStatus e={e} /> },
    { key: 'created', header: 'Added', hideOnMobile: true, render: (e) => <span className="muted">{relativeTime(e.createdAt)}</span> },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (e) =>
        authz.can('endpoints.manage', `pod:${e.pod}`) && (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${e.host}`} />}
            items={[{ label: 'Remove endpoint', icon: IconTrash, danger: true, onSelect: () => remove(e) }]}
          />
        ),
    },
  ]

  return (
    <div className="stack">
      {forwards.map((e) => (
        <Callout key={e.id} tone="warning" icon={IconInfo} title={`One step left for ${endpointAddress(e)}`}>
          {e.status?.forwardHint ? (
            <>
              Your router didn’t accept an automatic port forward. Add this rule in its admin page:
              <div className="forward-hint mono">{e.status.forwardHint}</div>
            </>
          ) : (
            e.status?.message || 'Forward the port on your router to this server.'
          )}
        </Callout>
      ))}
      <Panel
        flush
        title={pod ? 'Endpoints' : undefined}
        description={pod ? 'Public addresses that route to this pod.' : undefined}
        actions={
          pod &&
          canManage && (
            <Button size="sm" icon={IconAdd} onClick={() => setAdding(true)}>
              Add endpoint
            </Button>
          )
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load endpoints" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Endpoints"
            columns={columns}
            rows={q.data?.endpoints}
            loading={q.isPending}
            rowKey={(e) => e.id}
            empty={
              <EmptyState
                compact={!!pod}
                icon={IconEndpoints}
                title={pod ? 'Not published yet' : 'No endpoints yet'}
                description={
                  pod
                    ? 'Give this pod a public address such as mc.example.dev.'
                    : 'Publish a pod on your domain: a website at blog.example.dev or a game server at mc.example.dev.'
                }
                actions={
                  canManage && (
                    <Button variant={pod ? 'secondary' : 'primary'} icon={IconAdd} onClick={() => setAdding(true)}>
                      Add endpoint
                    </Button>
                  )
                }
              />
            }
          />
        )}
      </Panel>
      {adding && <EndpointDialog open onClose={() => setAdding(false)} pod={pod} pods={pods.data} />}
      {confirmNode}
    </div>
  )
}


const KIND_HELP: Record<EndpointKind, string> = {
  http: 'Websites and APIs. Served through the Cloudflare tunnel with HTTPS; no router setup.',
  tcp: 'Game servers and other TCP services. Opens a port on this server and points DNS at your public IP.',
  udp: 'Voice chat and other UDP services. Opens a port on this server and points DNS at your public IP.',
}

export function EndpointDialog({
  open,
  onClose,
  pod,
  pods,
  hint,
}: {
  open: boolean
  onClose: () => void
  /** Fixed target pod (pod detail). */
  pod?: Pod
  /** Choices when no pod is fixed. */
  pods?: Pod[]
  hint?: EndpointHint
}) {
  const authz = useAuthz()
  const zones = useZones(open)
  const qc = useQueryClient()
  const toast = useToast()
  const choices = useMemo(
    () => (pod ? [pod] : (pods ?? []).filter((p) => authz.can('endpoints.manage', `pod:${p.name}`))),
    [pod, pods, authz],
  )
  const [podName, setPodName] = useState(pod?.name ?? '')
  const target = choices.find((p) => p.name === podName)
  const [kind, setKind] = useState<EndpointKind>(hint?.protocol ?? 'http')
  const [port, setPort] = useState(hint ? String(hint.port) : '')
  const [publicPort, setPublicPort] = useState('')
  const [srv, setSrv] = useState(hint?.srv ?? '')
  const [zone, setZone] = useState('')
  const [sub, setSub] = useState(defaultSub(pod?.name, hint))
  const [manualHost, setManualHost] = useState('')
  const [submitted, setSubmitted] = useState(false)

  useEffect(() => {
    if (!zone && zones.data?.length) setZone(zones.data[0].name)
  }, [zones.data, zone])

  // Prefill port from the chosen pod.
  useEffect(() => {
    if (hint || !target) return
    const ports = target.ports ?? []
    if (!ports.some((p) => String(p.port) === port) && ports.length) {
      setPort(String(ports[0].port))
      if (ports[0].protocol === 'udp') setKind('udp')
    }
    if (!sub) setSub(target.name)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target?.name])

  const zonesMissing = zones.data === null
  const host = zonesMissing ? manualHost.trim().toLowerCase() : sub.trim().toLowerCase() ? `${sub.trim().toLowerCase()}.${zone}` : zone
  const portNum = Number(port)
  const errs = {
    pod: !podName ? 'Choose a pod.' : null,
    host: !host || (!zonesMissing && !zone) ? 'Choose an address.' : !/^[a-z0-9.-]+$/.test(host) ? 'Use letters, digits, dots and dashes.' : null,
    port: !(portNum >= 1 && portNum <= 65535) ? 'Enter a port between 1 and 65535.' : null,
  }

  const create = useMutation({
    mutationFn: () =>
      api<{ endpoint: Endpoint }>('/endpoints', {
        method: 'POST',
        body: {
          host,
          kind,
          pod: podName,
          port: portNum,
          ...(kind !== 'http' && publicPort ? { publicPort: Number(publicPort) } : {}),
          ...(kind !== 'http' && srv.trim() ? { srv: srv.trim() } : {}),
        },
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['endpoints'] })
      qc.invalidateQueries({ queryKey: wk.endpoints(podName) })
      toast.success('Endpoint added', host)
      onClose()
    },
    onError: (e) => toast.error(e, 'Could not add the endpoint'),
  })

  return (
    <Dialog
      open={open}
      onClose={() => !create.isPending && onClose()}
      title="Add endpoint"
      description="A public address on your domain that routes to a pod."
      wide
      onSubmit={() => {
        setSubmitted(true)
        if (!errs.pod && !errs.host && !errs.port) create.mutate()
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={create.isPending}>
            Add endpoint
          </Button>
        </>
      }
    >
      <div className="stack">
        {!pod && (
          <Field label="Pod" error={submitted ? errs.pod : null}>
            <Select value={podName} onChange={(e) => setPodName(e.target.value)}>
              <option value="">Choose a pod…</option>
              {choices.map((p) => (
                <option key={p.name} value={p.name}>
                  {p.name}
                </option>
              ))}
            </Select>
          </Field>
        )}
        <div className="field">
          <span className="field__label">Type</span>
          <Segmented<EndpointKind>
            label="Endpoint type"
            value={kind}
            onChange={setKind}
            options={[
              { key: 'http', label: 'Website (HTTP)' },
              { key: 'tcp', label: 'TCP' },
              { key: 'udp', label: 'UDP' },
            ]}
          />
          <div className="field__hint">{KIND_HELP[kind]}</div>
        </div>
        {zonesMissing ? (
          <Field label="Address" hint="The full hostname, e.g. mc.example.dev" error={submitted ? errs.host : null}>
            <Input mono autoComplete="off" spellCheck={false} value={manualHost} onChange={(e) => setManualHost(e.target.value)} placeholder="mc.example.dev" />
          </Field>
        ) : (
          <div className="field">
            <label className="field__label" htmlFor="ep-sub">
              Address
            </label>
            <div className="host-input">
              <Input
                id="ep-sub"
                mono
                autoComplete="off"
                spellCheck={false}
                value={sub}
                onChange={(e) => setSub(e.target.value.toLowerCase().replace(/\s/g, ''))}
                placeholder="mc"
                aria-label="Subdomain"
              />
              <span className="host-input__dot">.</span>
              <Select value={zone} onChange={(e) => setZone(e.target.value)} aria-label="Domain" disabled={!zones.data?.length}>
                {(zones.data ?? []).map((z) => (
                  <option key={z.id} value={z.name}>
                    {z.name}
                  </option>
                ))}
                {zones.data?.length === 0 && <option value="">No domains in Cloudflare</option>}
              </Select>
            </div>
            {submitted && errs.host ? (
              <div className="field__error">{errs.host}</div>
            ) : (
              <div className="field__hint">
                {host ? (
                  <>
                    People connect to <span className="mono">{kind === 'http' ? `https://${host}` : srv ? host : `${host}:${publicPort || port || '…'}`}</span>
                  </>
                ) : (
                  'Leave the subdomain empty to use the domain itself.'
                )}
              </div>
            )}
          </div>
        )}
        <div className="form-grid">
          <Field label="Pod port" error={submitted ? errs.port : null} hint={target?.ports?.length ? undefined : 'The port the app listens on inside the pod.'}>
            {target?.ports?.length && !hint ? (
              <Select value={port} onChange={(e) => setPort(e.target.value)}>
                {target.ports.map((p) => (
                  <option key={`${p.protocol}${p.port}`} value={p.port}>
                    {p.port}/{p.protocol}
                    {p.name ? ` (${p.name})` : ''}
                  </option>
                ))}
              </Select>
            ) : (
              <Input type="number" min={1} max={65535} value={port} onChange={(e) => setPort(e.target.value)} />
            )}
          </Field>
          {kind !== 'http' && (
            <Field label="Public port" optional hint="Defaults to the pod port.">
              <Input type="number" min={1} max={65535} value={publicPort} placeholder={port} onChange={(e) => setPublicPort(e.target.value)} />
            </Field>
          )}
        </div>
        {kind === 'tcp' && (
          <Field label="SRV service" optional hint="Lets players connect without a port, e.g. minecraft creates _minecraft._tcp.">
            <Input mono autoComplete="off" spellCheck={false} value={srv} onChange={(e) => setSrv(e.target.value)} placeholder="minecraft" />
          </Field>
        )}
      </div>
    </Dialog>
  )
}

function defaultSub(podName?: string, hint?: EndpointHint): string {
  if (hint?.srv === 'minecraft') return 'mc'
  return podName ?? ''
}
