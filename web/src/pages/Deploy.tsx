import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Disclosure, EmptyState, Field, Input, PageHeader, Panel, Select, Skeleton, useToast } from '../components'
import { IconAdd, IconDeploy, IconInfo, IconApps, IconLayer, IconWarning } from '../icons'
import { ComposeDeploy } from '../features/compose/ComposeDeploy'
import { api, errorMessage } from '../lib/api'
import { formatMB, ISOLATION, podNameError, podPath, useNodes, useRuntimes, useTemplates, wk } from '../lib/pods'
import { useAuthz } from '../lib/session'
import type { DeployPreview, DeployResult, Isolation, Pod, Template } from '../lib/workloads'
import { Notes, templateIcon } from '../features/pods/bits'
import {
  cleanParams,
  draftErrors,
  draftToSpec,
  emptyDraft,
  hasErrors,
  initialParams,
  paramErrors,
  ParamsForm,
  SpecForm,
  type ParamValues,
} from '../features/pods/SpecForm'
import type { DeployedState } from './PodDetail'

const CATEGORIES: { key: string; label: string; description: string }[] = [
  { key: 'games', label: 'Games', description: 'Servers for you and your friends.' },
  { key: 'web', label: 'Websites and apps', description: 'Sites, APIs and apps from a Git repo or folder.' },
  { key: 'data', label: 'Databases', description: 'Storage for your other pods.' },
  { key: 'dev', label: 'Machines and tools', description: 'General-purpose boxes and any container image.' },
]

export function Deploy() {
  const [params] = useSearchParams()
  const templates = useTemplates()
  const id = params.get('template')
  if (params.get('custom')) return <CustomDeploy />
  if (params.get('compose')) return <ComposeDeploy />
  if (id) {
    if (templates.isPending) return <DeployLoading />
    const t = templates.data?.find((x) => x.id === id)
    if (!t)
      return (
        <>
          <PageHeader title="Deploy" back={{ to: '/deploy', label: 'Templates' }} />
          <Panel>
            <EmptyState icon={IconWarning} title="Template not found" description={`There is no template called “${id}”.`} />
          </Panel>
        </>
      )
    return <TemplateDeploy key={t.id} template={t} />
  }
  return <Gallery />
}

function DeployLoading() {
  return (
    <>
      <PageHeader title="Deploy" back={{ to: '/deploy', label: 'Templates' }} />
      <Panel padded>
        <Skeleton height={18} width={220} />
      </Panel>
    </>
  )
}

function Gallery() {
  const templates = useTemplates()
  const navigate = useNavigate()
  const groups = useMemo(() => {
    const list = templates.data ?? []
    const known = CATEGORIES.map((c) => ({ ...c, items: list.filter((t) => t.category === c.key) }))
    const other = list.filter((t) => !CATEGORIES.some((c) => c.key === t.category))
    if (other.length) known.push({ key: 'other', label: 'More', description: 'Templates added on this cluster.', items: other })
    return known.filter((g) => g.items.length)
  }, [templates.data])

  return (
    <>
      <PageHeader title="Deploy" description="Pick a template, answer a few questions, and Cloudify starts it on one of your servers." />
      {templates.isError && (
        <Callout tone="danger" icon={IconWarning} className="mb-16">
          {errorMessage(templates.error)}
        </Callout>
      )}
      <div className="stack" style={{ ['--gap' as string]: '36px' }}>
        {templates.isPending ? (
          <div className="tpl-grid">
            {[0, 1, 2, 3].map((i) => (
              <div key={i} className="tpl-card" aria-hidden>
                <Skeleton width={40} height={40} radius={12} />
                <Skeleton width="60%" />
                <Skeleton width="90%" height={12} />
              </div>
            ))}
          </div>
        ) : (
          groups.map((g) => (
            <section key={g.key}>
              <div className="section-head">
                <h2 className="section-head__title">{g.label}</h2>
                <p className="section-head__desc">{g.description}</p>
              </div>
              <div className="tpl-grid">
                {g.items.map((t) => {
                  const Icon = templateIcon(t.icon)
                  return (
                    <button key={t.id} type="button" className="tpl-card" onClick={() => navigate(`/deploy?template=${encodeURIComponent(t.id)}`)}>
                      <span className="tpl-card__icon">
                        <Icon size={22} />
                      </span>
                      <span className="tpl-card__name">
                        {t.name}
                        {!t.builtin && <Badge>Custom</Badge>}
                      </span>
                      <span className="tpl-card__desc">{t.description}</span>
                    </button>
                  )
                })}
                {g.key === 'dev' && (
                  <button type="button" className="tpl-card tpl-card--plain" onClick={() => navigate('/apps')}>
                    <span className="tpl-card__icon">
                      <IconApps size={22} />
                    </span>
                    <span className="tpl-card__name">App catalog</span>
                    <span className="tpl-card__desc">Nextcloud, Immich, Vaultwarden, Jellyfin and more, ready to deploy with their databases.</span>
                  </button>
                )}
                {g.key === 'dev' && (
                  <button type="button" className="tpl-card tpl-card--plain" onClick={() => navigate('/deploy?compose=1')}>
                    <span className="tpl-card__icon">
                      <IconLayer size={22} />
                    </span>
                    <span className="tpl-card__name">Docker Compose</span>
                    <span className="tpl-card__desc">Paste a compose file. Every service becomes a pod, and they reach each other by name.</span>
                  </button>
                )}
                {g.key === 'dev' && (
                  <button type="button" className="tpl-card tpl-card--plain" onClick={() => navigate('/deploy?custom=1')}>
                    <span className="tpl-card__icon">
                      <IconAdd size={22} />
                    </span>
                    <span className="tpl-card__name">Custom pod</span>
                    <span className="tpl-card__desc">Set image, isolation, ports, volumes and environment yourself.</span>
                  </button>
                )}
              </div>
            </section>
          ))
        )}
      </div>
    </>
  )
}

function suggestName(t: Template): string {
  if (t.id.startsWith('minecraft')) return 'minecraft'
  return t.id.replace(/-(app|box|site)$/, '').slice(0, 40)
}

/** Debounced server-side render of the template, for the spec preview. */
function usePreview(template: string, name: string, params: ParamValues, node: string) {
  const [data, setData] = useState<DeployPreview | null>(null)
  const [error, setError] = useState<string | null>(null)
  const key = JSON.stringify({ template, name, params, node })
  const seq = useRef(0)
  useEffect(() => {
    const my = ++seq.current
    const t = setTimeout(async () => {
      try {
        const r = await api<DeployPreview>('/deploy/preview', { method: 'POST', body: { template, name: name || template, params, ...(node ? { node } : {}) } })
        if (my === seq.current) {
          setData(r)
          setError(null)
        }
      } catch (e) {
        if (my === seq.current) setError(errorMessage(e))
      }
    }, 350)
    return () => clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])
  return { data, error }
}

function TemplateDeploy({ template: t }: { template: Template }) {
  const authz = useAuthz()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const nodes = useNodes(authz.can('nodes.view'))
  const [name, setName] = useState(() => suggestName(t))
  const [values, setValues] = useState<ParamValues>(() => initialParams(t))
  const [node, setNode] = useState('')
  const [submitted, setSubmitted] = useState(false)
  const [busy, setBusy] = useState(false)
  const clean = useMemo(() => cleanParams(t, values), [t, values])
  const preview = usePreview(t.id, name, clean, node)
  const Icon = templateIcon(t.icon)
  const nameErr = podNameError(name)
  const pErrs = paramErrors(t, values)
  const spec = preview.data?.spec
  const iso: Isolation = spec?.isolation ?? 'container'
  const onlineNodes = (nodes.data ?? []).filter((n) => n.online && !n.cordoned)

  const deploy = async () => {
    setSubmitted(true)
    if (nameErr || hasErrors(pErrs)) return
    setBusy(true)
    try {
      const r = await api<DeployResult>('/deploy', { method: 'POST', body: { template: t.id, name, params: clean, ...(node ? { node } : {}) } })
      qc.setQueryData(wk.pod(r.pod.name), r.pod as Pod)
      qc.invalidateQueries({ queryKey: wk.pods })
      toast.success('Deploying', `${r.pod.name} is starting.`)
      const state: DeployedState = { deployed: true, suggestedEndpoints: r.suggestedEndpoints, notes: r.notes }
      navigate(podPath(r.pod.name), { state })
    } catch (e) {
      toast.error(e, 'Could not deploy')
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <PageHeader
        back={{ to: '/deploy', label: 'Templates' }}
        title={
          <span className="row" style={{ ['--gap' as string]: '14px', flexWrap: 'nowrap' }}>
            <span className="tpl-card__icon tpl-card__icon--lg">
              <Icon size={24} />
            </span>
            <span>{t.name}</span>
          </span>
        }
        description={t.description}
      />
      <form
        className="deploy-grid"
        onSubmit={(e) => {
          e.preventDefault()
          void deploy()
        }}
      >
        <div className="stack">
          <Panel title="Name">
            <Field label="Pod name" hint="Used in addresses and when sharing access, e.g. pod:minecraft." error={submitted || name ? nameErr : null}>
              <Input mono value={name} onChange={(e) => setName(e.target.value.toLowerCase().replace(/\s/g, '-'))} autoComplete="off" spellCheck={false} />
            </Field>
          </Panel>
          {(t.params?.length ?? 0) > 0 && (
            <Panel title="Settings">
              <ParamsForm template={t} values={values} onChange={setValues} submitted={submitted} />
            </Panel>
          )}
          {onlineNodes.length > 1 && (
            <Panel title="Server">
              <Field label="Run on" hint="Automatic picks the server with the most free memory that can run this pod.">
                <Select value={node} onChange={(e) => setNode(e.target.value)}>
                  <option value="">Automatic</option>
                  {onlineNodes.map((n) => (
                    <option key={n.id} value={n.id} disabled={!n.hardware.runtimes[iso]}>
                      {n.name}
                      {n.hardware.memoryMB ? `, ${formatMB(n.hardware.memFreeMB)} free` : ''}
                      {!n.hardware.runtimes[iso] ? ` (can’t run ${ISOLATION[iso].short.toLowerCase()} pods)` : ''}
                    </option>
                  ))}
                </Select>
              </Field>
            </Panel>
          )}
          <Panel padded>
            <Disclosure summary="Rendered pod spec" hint="What will be created">
              {preview.error ? (
                <p className="field__error">{preview.error}</p>
              ) : spec ? (
                <pre className="code-block">{JSON.stringify(spec, null, 2)}</pre>
              ) : (
                <Skeleton height={80} />
              )}
            </Disclosure>
          </Panel>
        </div>
        <aside className="deploy-aside">
          <Panel title="Summary">
            <dl className="kv kv--stacked">
              <dt>Image</dt>
              <dd className="mono break">{spec?.image ?? '…'}</dd>
              <dt>Isolation</dt>
              <dd>{ISOLATION[iso].label}</dd>
              <dt>Memory</dt>
              <dd>{spec?.memoryMB ? formatMB(spec.memoryMB) : 'No cap'}</dd>
              {spec?.ports?.length ? (
                <>
                  <dt>Ports</dt>
                  <dd className="mono">{spec.ports.map((p) => `${p.port}/${p.protocol}`).join(', ')}</dd>
                </>
              ) : null}
              {spec?.volumes?.length ? (
                <>
                  <dt>Persistent data</dt>
                  <dd className="mono">{spec.volumes.map((v) => v.path).join(', ')}</dd>
                </>
              ) : null}
              {t.secrets?.length ? (
                <>
                  <dt>Generated secrets</dt>
                  <dd className="mono">{t.secrets.map((s) => s.name).join(', ')}</dd>
                </>
              ) : null}
            </dl>
            {preview.error && (
              <Callout tone="warning" icon={IconWarning} className="mt-16">
                {preview.error}
              </Callout>
            )}
            <Button type="submit" variant="primary" block icon={IconDeploy} loading={busy} className="mt-16">
              Deploy {name || 'pod'}
            </Button>
            {(preview.data?.endpoints?.length ?? 0) > 0 && (
              <p className="muted aside-note">
                <IconInfo size={14} /> After deploying you can publish {preview.data!.endpoints!.map((e) => e.label?.toLowerCase() || `port ${e.port}`).join(' and ')} on your domain.
              </p>
            )}
          </Panel>
          {t.notes && (
            <Panel title="Good to know">
              <Notes text={t.notes} />
            </Panel>
          )}
        </aside>
      </form>
    </>
  )
}

function CustomDeploy() {
  const authz = useAuthz()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const nodes = useNodes(authz.can('nodes.view'))
  const runtimes = useRuntimes()
  const [draft, setDraft] = useState(emptyDraft)
  const [submitted, setSubmitted] = useState(false)
  const [busy, setBusy] = useState(false)
  const errs = draftErrors(draft, 'create')

  // Which isolation levels can run anywhere: from all nodes when visible, else this node.
  const availability = useMemo(() => {
    if (nodes.data?.length) {
      const on = nodes.data.filter((n) => n.online && !n.cordoned)
      return {
        container: on.some((n) => n.hardware.runtimes.container),
        sandbox: on.some((n) => n.hardware.runtimes.sandbox),
        vm: on.some((n) => n.hardware.runtimes.vm),
      }
    }
    const r = runtimes.data?.runtimes
    if (!r) return undefined
    return { container: !!r.container?.available, sandbox: !!r.sandbox?.available, vm: !!r.vm?.available }
  }, [nodes.data, runtimes.data])

  return (
    <>
      <PageHeader back={{ to: '/deploy', label: 'Templates' }} title="Custom pod" description="Run any container image or a fresh Ubuntu VM with exactly the settings you choose." />
      <form
        className="deploy-grid"
        onSubmit={async (e) => {
          e.preventDefault()
          setSubmitted(true)
          if (hasErrors(errs)) return
          setBusy(true)
          try {
            const r = await api<{ pod: Pod }>('/pods', { method: 'POST', body: draftToSpec(draft) })
            qc.setQueryData(wk.pod(r.pod.name), r.pod)
            qc.invalidateQueries({ queryKey: wk.pods })
            toast.success('Deploying', `${r.pod.name} is starting.`)
            const state: DeployedState = { deployed: true }
            navigate(podPath(r.pod.name), { state })
          } catch (err) {
            toast.error(err, 'Could not create the pod')
          } finally {
            setBusy(false)
          }
        }}
      >
        <Panel padded>
          <SpecForm value={draft} onChange={setDraft} mode="create" nodes={nodes.data} availability={availability} submitted={submitted} />
        </Panel>
        <aside className="deploy-aside">
          <Panel title="Summary">
            <dl className="kv kv--stacked">
              <dt>Name</dt>
              <dd className="mono">{draft.name || '…'}</dd>
              <dt>Image</dt>
              <dd className="mono break">{draft.image || (draft.isolation === 'vm' ? 'ubuntu-24.04' : '…')}</dd>
              <dt>Isolation</dt>
              <dd>{ISOLATION[draft.isolation].label}</dd>
              <dt>Ports</dt>
              <dd className="mono">{draft.ports.filter((p) => p.port).map((p) => `${p.port}/${p.protocol}`).join(', ') || 'None'}</dd>
              <dt>Volumes</dt>
              <dd className="mono">{draft.volumes.filter((v) => v.path).map((v) => v.path).join(', ') || 'None'}</dd>
            </dl>
            {submitted && hasErrors(errs) && (
              <Callout tone="danger" icon={IconWarning} className="mt-16">
                Fix the highlighted fields first.
              </Callout>
            )}
            <Button type="submit" variant="primary" block icon={IconDeploy} loading={busy} className="mt-16">
              Create pod
            </Button>
          </Panel>
          <Panel padded>
            <p className="muted aside-note" style={{ marginTop: 0 }}>
              Prefer a guided setup?{' '}
              <button type="button" className="link-btn" onClick={() => navigate('/deploy')}>
                Browse templates
              </button>
            </p>
          </Panel>
        </aside>
      </form>
    </>
  )
}
