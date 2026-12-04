import { useEffect, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Disclosure,
  EmptyState,
  Field,
  Input,
  PageHeader,
  Panel,
  Select,
  Table,
  Textarea,
  useToast,
  type Column,
} from '../../components'
import { IconAdd, IconCheck, IconInfo, IconPlay, IconRefresh, IconTrash, IconWarning } from '../../icons'
import { api, ApiError, errorMessage } from '../../lib/api'
import { useNodes } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import { generateSecret, pk, type ComposeChange, type ComposePlan, type ComposeSource, type ComposeVariable } from '../../lib/projects'
import { initialValues, needs as appNeeds, randomValue, type CatalogApp } from '../../lib/catalog'

interface PreviewResult {
  plan: ComposePlan
  changes: ComposeChange[]
  projectExists: boolean
}

const ACTION_LABEL: Record<ComposeChange['action'], string> = {
  create: 'New',
  update: 'Update',
  remove: 'Remove',
  keep: 'Kept (not in the file)',
  conflict: 'Name taken',
}

function guessProject(compose: string): string {
  const m = /^name:\s*["']?([A-Za-z0-9_-]+)/m.exec(compose)
  return (m?.[1] ?? '').toLowerCase().replace(/[^a-z0-9-]+/g, '-')
}

/** Deploy → Docker Compose: paste a compose file, check what it becomes, apply. */
export function ComposeDeploy() {
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const authz = useAuthz()
  const nodes = useNodes(authz.can('nodes.view'))
  const [project, setProject] = useState(params.get('project') ?? '')
  const [env, setEnv] = useState(params.get('env') ?? 'production')
  const [compose, setCompose] = useState('')
  const [dotenv, setDotenv] = useState('')
  const [files, setFiles] = useState<{ path: string; content: string }[]>([])
  const [vars, setVars] = useState<Record<string, string>>({})
  const [node, setNode] = useState('')
  const [removeMissing, setRemoveMissing] = useState(false)
  const [preview, setPreview] = useState<PreviewResult | null>(null)
  const [needs, setNeeds] = useState<ComposeVariable[] | null>(null)
  const editing = !!params.get('project')
  const appRef = params.get('app')
  const [app, setApp] = useState<CatalogApp | null>(null)
  const [appError, setAppError] = useState<string | null>(null)

  // Deploying an app from the catalog: load its compose file and variables.
  useEffect(() => {
    if (!appRef) return
    const i = appRef.indexOf('/')
    api<{ app: CatalogApp }>(`/catalog/apps/${encodeURIComponent(appRef.slice(0, i))}/${encodeURIComponent(appRef.slice(i + 1))}`)
      .then((r) => {
        setApp(r.app)
        setCompose(r.app.compose ?? '')
        setProject((p) => p || r.app.id)
        setVars(initialValues(r.app))
      })
      .catch((e) => setAppError(errorMessage(e)))
  }, [appRef])

  // Updating an existing stack: load its file.
  useEffect(() => {
    const p = params.get('project')
    if (!p) return
    const e = params.get('env') ?? 'production'
    api<{ source?: ComposeSource }>(`/stacks/${encodeURIComponent(`${p}.${e}`)}`)
      .then((r) => {
        if (!r.source) return
        setCompose(r.source.compose)
        setDotenv(r.source.dotenv ?? '')
        setFiles(Object.entries(r.source.files ?? {}).map(([path, content]) => ({ path, content })))
        setVars(r.source.variables ?? {})
      })
      .catch(() => undefined)
  }, [params])

  const body = (): Record<string, unknown> => ({
    project: project.trim(),
    environment: env.trim(),
    compose,
    dotenv,
    files: Object.fromEntries(files.filter((f) => f.path.trim()).map((f) => [f.path.trim().replace(/^\.\//, ''), f.content])),
    variables: vars,
    node,
    removeMissing,
    ...(app ? { app: `${app.source}/${app.id}` } : {}),
  })

  const check = useMutation({
    mutationFn: () => api<PreviewResult>('/stacks/preview', { method: 'POST', body: body() }),
    onSuccess: (r) => {
      setPreview(r)
      setNeeds(r.plan.variables.filter((v) => v.required && !v.set))
    },
    onError: (e) => {
      setPreview(null)
      if (e instanceof ApiError && e.code === 'needs_variables')
        setNeeds(((e.details as ComposePlan | undefined)?.variables ?? []).filter((v) => v.required && !v.set))
    },
  })
  const apply = useMutation({
    mutationFn: () => api<{ created: string[]; updated: string[] }>('/stacks', { method: 'POST', body: body() }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: pk.all })
      qc.invalidateQueries({ queryKey: pk.stacks })
      toast.success(
        editing ? 'Stack updated' : app ? `${app.name} is starting` : 'Stack deployed',
        app?.notes ?? `${r.created.length} new, ${r.updated.length} updated. Pods start in dependency order.`,
      )
      navigate(`/projects/${encodeURIComponent(project.trim())}?env=${encodeURIComponent(env.trim())}`)
    },
  })

  const missing = (needs ?? []).filter((v) => !vars[v.name])
  const appMissing = (app?.variables ?? []).filter((v) => v.required && !vars[v.name]?.trim())
  const canCheck = compose.trim() !== '' && /^[a-z0-9][a-z0-9-]*$/.test(project.trim()) && appMissing.length === 0
  const blocked = !preview || missing.length > 0 || preview.changes.some((c) => c.action === 'conflict')

  const changeCols: Column<ComposeChange>[] = [
    { key: 'service', header: 'Service', primary: true, render: (c) => <span style={{ fontWeight: 550 }}>{c.service}</span> },
    { key: 'pod', header: 'Pod', render: (c) => <span className="mono">{c.pod}</span> },
    {
      key: 'image',
      header: 'Image',
      hideOnMobile: true,
      render: (c) => <span className="mono muted truncate">{preview?.plan.pods.find((p) => p.spec.name === c.pod)?.spec.image ?? '–'}</span>,
    },
    {
      key: 'waits',
      header: 'Starts after',
      hideOnMobile: true,
      render: (c) => {
        const deps = preview?.plan.pods.find((p) => p.spec.name === c.pod)?.dependsOn ?? []
        return deps.length ? (
          <span className="muted">{deps.map((d) => `${d.pod.replace(`${project}-`, '')} (${d.condition})`).join(', ')}</span>
        ) : (
          <span className="muted">–</span>
        )
      },
    },
    {
      key: 'action',
      header: 'Change',
      render: (c) => (
        <Badge tone={c.action === 'conflict' || c.action === 'remove' ? 'danger' : c.action === 'create' ? 'success' : 'neutral'}>
          {ACTION_LABEL[c.action]}
        </Badge>
      ),
    },
  ]

  return (
    <>
      <PageHeader
        title={editing ? `Update ${project} (${env})` : app ? `Deploy ${app.name}` : appRef ? 'Deploy an app' : 'Deploy a Docker Compose file'}
        description={app ? app.description : 'Each service becomes a pod in a project. Services reach each other by their names, as in Docker Compose.'}
        back={
          editing
            ? { to: `/projects/${encodeURIComponent(project)}`, label: project }
            : appRef
              ? { to: '/apps', label: 'Apps' }
              : { to: '/deploy', label: 'Templates' }
        }
      />
      <div className="stack" style={{ ['--gap' as string]: '24px' }}>
        {appError && (
          <Callout tone="danger" icon={IconWarning} title="Could not load the app">
            {appError}
          </Callout>
        )}
        {app && !!app.variables?.length && (
          <Panel
            title={`${app.icon ?? ''} ${app.name}`.trim()}
            description={`Needs about ${appNeeds(app) || 'little'}. Generated values are stored sealed with the stack.`}
          >
            <div className="form-grid">
              {app.variables.map((v) => (
                <Field key={v.name} label={v.label} optional={!v.required} hint={v.help}>
                  <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
                    <Input
                      mono={v.secret}
                      value={vars[v.name] ?? ''}
                      onChange={(e) => setVars({ ...vars, [v.name]: e.target.value })}
                      type={v.secret ? 'password' : 'text'}
                      autoComplete="off"
                    />
                    {v.generate ? (
                      <Button
                        size="sm"
                        variant="ghost"
                        icon={IconRefresh}
                        iconOnly
                        aria-label={`Generate ${v.label}`}
                        onClick={() => setVars({ ...vars, [v.name]: randomValue(v.generate!) })}
                      />
                    ) : null}
                  </div>
                </Field>
              ))}
            </div>
          </Panel>
        )}
        <Panel
          title={app ? 'Project' : 'Compose file'}
          footer={
            <Button variant="primary" icon={IconCheck} disabled={!canCheck} loading={check.isPending} onClick={() => check.mutate()}>
              Check
            </Button>
          }
        >
          <div className="stack">
            <div className="form-grid">
              <Field label="Project" hint="Lowercase letters, digits and '-'. Pods are named <project>-<service>.">
                <Input
                  mono
                  value={project}
                  disabled={editing}
                  onChange={(e) => setProject(e.target.value.toLowerCase())}
                  placeholder={guessProject(compose) || 'myapp'}
                />
              </Field>
              <Field label="Environment">
                <Input mono value={env} disabled={editing} onChange={(e) => setEnv(e.target.value.toLowerCase())} />
              </Field>
            </div>
            {app ? (
              <Disclosure summary="Compose file" hint="What the app runs. You can change it before deploying.">
                <Textarea
                  className="input--mono"
                  rows={16}
                  value={compose}
                  spellCheck={false}
                  onChange={(e) => setCompose(e.target.value)}
                  style={{ marginTop: 8 }}
                />
              </Disclosure>
            ) : (
              <Field label="compose.yaml">
                <Textarea
                  className="input--mono"
                  rows={16}
                  value={compose}
                  spellCheck={false}
                  onChange={(e) => {
                    setCompose(e.target.value)
                    if (!project && !editing) setProject(guessProject(e.target.value))
                  }}
                  placeholder={'services:\n  app:\n    image: ...\n'}
                />
              </Field>
            )}
            <Disclosure summary=".env file" hint="Values for ${VARIABLES} in the file, as in Docker Compose">
              <Textarea
                className="input--mono"
                rows={6}
                value={dotenv}
                spellCheck={false}
                onChange={(e) => setDotenv(e.target.value)}
                style={{ marginTop: 8 }}
              />
            </Disclosure>
            <Disclosure summary="Other files" hint="Files the compose file refers to: env_file, config files mounted with ./path, secrets">
              <div className="stack" style={{ ['--gap' as string]: '12px', paddingTop: 8 }}>
                {files.map((f, i) => (
                  <div key={i} className="stack" style={{ ['--gap' as string]: '6px' }}>
                    <div className="row" style={{ ['--gap' as string]: '8px' }}>
                      <Input
                        mono
                        value={f.path}
                        placeholder="db.env or ./nginx.conf"
                        onChange={(e) => setFiles(files.map((x, j) => (j === i ? { ...x, path: e.target.value } : x)))}
                      />
                      <Button variant="ghost" iconOnly icon={IconTrash} aria-label="Remove file" onClick={() => setFiles(files.filter((_, j) => j !== i))} />
                    </div>
                    <Textarea
                      className="input--mono"
                      rows={4}
                      value={f.content}
                      spellCheck={false}
                      onChange={(e) => setFiles(files.map((x, j) => (j === i ? { ...x, content: e.target.value } : x)))}
                    />
                  </div>
                ))}
                <div>
                  <Button size="sm" icon={IconAdd} onClick={() => setFiles([...files, { path: '', content: '' }])}>
                    Add a file
                  </Button>
                </div>
              </div>
            </Disclosure>
            {nodes.data && nodes.data.length > 1 && !editing && (
              <Field label="Server" optional hint="Where new pods run. Pods that share a volume always run together.">
                <Select value={node} onChange={(e) => setNode(e.target.value)} className="input--narrow">
                  <option value="">Automatic</option>
                  {nodes.data.map((n) => (
                    <option key={n.id} value={n.id} disabled={!n.online}>
                      {n.name}
                    </option>
                  ))}
                </Select>
              </Field>
            )}
            {check.isError && !(check.error instanceof ApiError && check.error.code === 'needs_variables') && (
              <Callout tone="danger" icon={IconWarning} title="The file cannot be used yet">
                {errorMessage(check.error)}
              </Callout>
            )}
          </div>
        </Panel>

        {needs && needs.length > 0 && (
          <Panel
            title="Values to fill in"
            description="The file uses these but does not set them. Passwords can be generated; they are stored sealed with the stack."
          >
            <div className="stack" style={{ ['--gap' as string]: '12px' }}>
              {needs.map((v) => (
                <Field
                  key={v.name}
                  label={<span className="mono">{v.name}</span>}
                  hint={v.empty ? 'Left empty in the file; every service that uses it gets the same value.' : undefined}
                >
                  <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
                    <Input
                      mono
                      value={vars[v.name] ?? ''}
                      onChange={(e) => setVars({ ...vars, [v.name]: e.target.value })}
                      type={v.secret ? 'password' : 'text'}
                      autoComplete="off"
                    />
                    {v.secret && (
                      <Button size="sm" variant="ghost" icon={IconRefresh} onClick={() => setVars({ ...vars, [v.name]: generateSecret() })}>
                        Generate
                      </Button>
                    )}
                  </div>
                </Field>
              ))}
              <div>
                <Button icon={IconCheck} disabled={missing.length > 0} loading={check.isPending} onClick={() => check.mutate()}>
                  Check again
                </Button>
              </div>
            </div>
          </Panel>
        )}

        {preview && (
          <Panel
            flush
            title={`What happens in ${preview.plan.project} (${preview.plan.environment})`}
            description={preview.projectExists ? undefined : `A new project ${preview.plan.project} is created.`}
            footer={
              <>
                {preview.changes.some((c) => c.action === 'keep' || c.action === 'remove') && (
                  <label className="row" style={{ ['--gap' as string]: '8px', fontSize: 13.5, marginRight: 'auto' }}>
                    <input
                      type="checkbox"
                      checked={removeMissing}
                      onChange={(e) => {
                        setRemoveMissing(e.target.checked)
                        setPreview(null)
                      }}
                    />
                    Delete pods of services no longer in the file
                  </label>
                )}
                <Button variant="primary" icon={IconPlay} disabled={blocked} loading={apply.isPending} onClick={() => apply.mutate()}>
                  {editing ? 'Apply changes' : 'Deploy'}
                </Button>
              </>
            }
          >
            <Table caption="Services" columns={changeCols} rows={preview.changes} rowKey={(c) => c.pod} empty={<EmptyState compact title="No services" />} />
            <div className="stack panel--pad" style={{ ['--gap' as string]: '12px', padding: 16 }}>
              {apply.isError && (
                <Callout tone="danger" icon={IconWarning} title="Could not apply">
                  {errorMessage(apply.error)}
                </Callout>
              )}
              {preview.plan.warnings.length > 0 && (
                <Callout tone="warning" icon={IconWarning} title="Things Cloudify does differently">
                  <ul className="plain-list">
                    {preview.plan.warnings.map((w, i) => (
                      <li key={i}>{w}</li>
                    ))}
                  </ul>
                </Callout>
              )}
              {preview.plan.pods.some((p) => p.notes?.length) && (
                <Disclosure summary="Notes per service" defaultOpen={false}>
                  <ul className="plain-list" style={{ fontSize: 13 }}>
                    {preview.plan.pods.flatMap((p) => (p.notes ?? []).map((n, i) => <li key={p.service + i}>{`${p.service}: ${n}`}</li>))}
                  </ul>
                </Disclosure>
              )}
              {preview.plan.endpoints.length > 0 && (
                <Callout icon={IconInfo} title="Published ports">
                  {preview.plan.endpoints.map((e) => `${e.service} ${e.port}/${e.protocol} (${e.kind})`).join(', ')}. Give them a public address after
                  deploying, from the project page or a pod's Endpoints tab.
                </Callout>
              )}
            </div>
          </Panel>
        )}
      </div>
    </>
  )
}
