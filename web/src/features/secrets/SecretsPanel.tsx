import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  CopyButton,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  PasswordInput,
  Segmented,
  Select,
  Switch,
  Table,
  Textarea,
  useConfirm,
  useToast,
  type Column,
} from '../../components'
import { IconAdd, IconEdit, IconEye, IconEyeOff, IconMore, IconSecrets, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'
import { podPath, useNodes, usePods, useSecrets } from '../../lib/pods'
import { pk, type Project } from '../../lib/projects'
import { useAuthz } from '../../lib/session'
import type { Pod, SecretScope, SecretView } from '../../lib/workloads'

export const SCOPE_INFO: Record<SecretScope, { label: string; description: string }> = {
  global: { label: 'Global', description: 'Synced to every server in the cluster.' },
  machine: { label: 'Server', description: 'Stored only on one server.' },
  project: { label: 'Project', description: 'For the pods of one project or environment; only the project’s people see it.' },
  pod: { label: 'Pod', description: 'Stored with one pod, on that pod’s server.' },
}

const NAME_RE = /^[A-Za-z_][A-Za-z0-9_.-]*$/

/**
 * Secret list. With `pod`, shows that pod's secrets plus which secrets its
 * spec references. Otherwise `scope` filters the whole list.
 */
export function SecretsPanel({
  pod,
  scope,
  adding: addingProp,
  onAdding,
}: {
  pod?: Pod
  scope?: SecretScope
  adding?: boolean
  onAdding?: (v: boolean) => void
}) {
  const authz = useAuthz()
  const q = useSecrets(pod ? 'pod' : scope, pod?.name)
  const nodes = useNodes(authz.can('nodes.view'))
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [addingOwn, setAddingOwn] = useState(false)
  const adding = addingProp ?? addingOwn
  const setAdding = onAdding ?? setAddingOwn
  const [editing, setEditing] = useState<SecretView | null>(null)
  const res = (s: Pick<SecretView, 'scope' | 'target'>) => (s.scope === 'pod' ? `pod:${s.target}` : s.scope === 'project' ? `project:${s.target}` : '*')
  const canWriteHere = pod ? authz.can('secrets.write', `pod:${pod.name}`) : authz.canAny('secrets.write')
  const nodeName = (id?: string) => nodes.data?.find((n) => n.id === id)?.name ?? id

  const remove = (s: SecretView) =>
    confirm({
      title: `Delete ${s.name}?`,
      description: 'Pods that use it keep the old value until they restart, then fail to find it.',
      confirmLabel: 'Delete secret',
      onConfirm: async () => {
        await api(`/secrets/${encodeURIComponent(s.id)}`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: ['secrets'] })
        toast.success('Secret deleted', s.name)
      },
    })

  const columns: Column<SecretView>[] = [
    {
      key: 'name',
      header: 'Name',
      primary: true,
      render: (s) => (
        <div style={{ minWidth: 0 }}>
          <div className="mono truncate" style={{ fontWeight: 550 }}>
            {s.name}
          </div>
          {s.description && (
            <div className="muted truncate" style={{ fontSize: 12.5 }}>
              {s.description}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'scope',
      header: 'Scope',
      hideOnMobile: !!pod,
      render: (s) => (
        <span className="row" style={{ ['--gap' as string]: '6px', justifyContent: 'inherit' }}>
          <Badge tone={s.scope === 'global' ? 'accent' : 'neutral'}>{SCOPE_INFO[s.scope]?.label ?? s.scope}</Badge>
          {s.scope === 'pod' && !pod && (
            <Link to={podPath(s.target ?? '')} className="mono list-link" style={{ fontSize: 12.5 }}>
              {s.target}
            </Link>
          )}
          {s.scope === 'machine' && <span className="muted">{nodeName(s.target)}</span>}
          {s.scope === 'project' && <span className="mono muted" style={{ fontSize: 12.5 }}>{s.target}</span>}
        </span>
      ),
    },
    {
      key: 'value',
      header: 'Value',
      render: (s) => (authz.can('secrets.reveal', res(s)) ? <RevealValue secret={s} /> : <span className="subtle">Hidden</span>),
    },
    {
      key: 'updated',
      header: 'Updated',
      hideOnMobile: true,
      render: (s) => (
        <span className="muted" title={`Version ${s.version}`}>
          {relativeTime(s.updatedAt)}
        </span>
      ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (s) =>
        authz.can('secrets.write', res(s)) && (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${s.name}`} />}
            items={[
              { label: 'Change value', icon: IconEdit, onSelect: () => setEditing(s) },
              { label: 'Delete secret', icon: IconTrash, danger: true, onSelect: () => remove(s) },
            ]}
          />
        ),
    },
  ]

  const refs = pod?.secrets ?? []
  const known = new Set((q.data?.secrets ?? []).map((s) => s.name))

  return (
    <div className="stack">
      <Panel
        flush
        title={pod ? 'Pod secrets' : undefined}
        description={pod ? SCOPE_INFO.pod.description + ' Values are encrypted and never shown in lists.' : undefined}
        actions={
          pod &&
          canWriteHere && (
            <Button size="sm" icon={IconAdd} onClick={() => setAdding(true)}>
              Add secret
            </Button>
          )
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load secrets" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Secrets"
            columns={columns}
            rows={q.data?.secrets}
            loading={q.isPending}
            rowKey={(s) => s.id}
            empty={
              <EmptyState
                compact={!!pod}
                icon={IconSecrets}
                title="No secrets yet"
                description={
                  pod
                    ? 'Store passwords and API keys for this pod. They reach the pod as environment variables or files.'
                    : 'Store a password or API key once and hand it to pods as an environment variable or file.'
                }
                actions={
                  canWriteHere && (
                    <Button variant={pod ? 'secondary' : 'primary'} icon={IconAdd} onClick={() => setAdding(true)}>
                      Add secret
                    </Button>
                  )
                }
              />
            }
          />
        )}
      </Panel>
      {pod && refs.length > 0 && (
        <Panel title="Used by this pod" description="Secrets the pod’s settings ask for, and how they arrive." flush>
          <ul className="list">
            {refs.map((r) => (
              <li key={r.name}>
                <span className="list__icon">
                  <IconSecrets size={18} />
                </span>
                <div className="list__main">
                  <div className="list__title mono">{r.name}</div>
                  <div className="list__meta">
                    {[r.env && `Environment variable ${r.env}`, r.file && `File ${r.file.startsWith('/') ? r.file : `/run/cloudify/secrets/${r.file}`}`]
                      .filter(Boolean)
                      .join(', ')}
                  </div>
                </div>
                {!known.has(r.name) && q.data && <Badge tone="warning">Not found in pod scope</Badge>}
              </li>
            ))}
          </ul>
        </Panel>
      )}
      {adding && <SecretDialog open onClose={() => setAdding(false)} pod={pod} defaultScope={scope} node={q.data?.node} />}
      {editing && <SecretDialog open onClose={() => setEditing(null)} existing={editing} node={q.data?.node} />}
      {confirmNode}
    </div>
  )
}

/** Reveal on click; hides itself again after 30 seconds. */
export function RevealValue({ secret }: { secret: SecretView }) {
  const [value, setValue] = useState<string | null>(null)
  const [left, setLeft] = useState(0)
  const [busy, setBusy] = useState(false)
  const toast = useToast()
  useEffect(() => {
    if (value === null) return
    if (left <= 0) {
      setValue(null)
      return
    }
    const t = setTimeout(() => setLeft((l) => l - 1), 1000)
    return () => clearTimeout(t)
  }, [value, left])

  if (value === null)
    return (
      <Button
        size="sm"
        variant="ghost"
        icon={IconEye}
        loading={busy}
        onClick={async () => {
          setBusy(true)
          try {
            const r = await api<{ value: string }>(`/secrets/${encodeURIComponent(secret.id)}/reveal`)
            setValue(r.value)
            setLeft(30)
          } catch (e) {
            toast.error(e, 'Could not reveal the secret')
          } finally {
            setBusy(false)
          }
        }}
      >
        Reveal
      </Button>
    )
  return (
    <span className="reveal">
      <code className="reveal__value" title={`Hides in ${left}s`}>
        {value}
      </code>
      <CopyButton value={value} label="Copy value" />
      <Button size="sm" variant="ghost" iconOnly icon={IconEyeOff} aria-label={`Hide (hides by itself in ${left}s)`} title={`Hide (auto in ${left}s)`} onClick={() => setValue(null)} />
    </span>
  )
}

export function SecretDialog({
  open,
  onClose,
  pod,
  existing,
  defaultScope,
  node,
}: {
  open: boolean
  onClose: () => void
  pod?: Pod
  existing?: SecretView
  defaultScope?: SecretScope
  /** The node answering the API (default target for server secrets). */
  node?: string
}) {
  const authz = useAuthz()
  const qc = useQueryClient()
  const toast = useToast()
  const pods = usePods({ enabled: !pod && !existing, poll: false })
  const nodes = useNodes(!pod && !existing && authz.can('nodes.view'))
  const projects = useQuery({
    queryKey: pk.all,
    queryFn: () => api<{ projects: Project[] }>('/projects').then((r) => r.projects ?? []),
    enabled: !pod && !existing,
  })
  const projectTargets = (projects.data ?? [])
    .flatMap((p) => [p.id, ...p.environments.map((e) => `${p.id}/${e}`)])
    .filter((t) => authz.can('secrets.write', `project:${t}`))
  const [scope, setScope] = useState<SecretScope>(existing?.scope ?? (pod ? 'pod' : !authz.can('secrets.write') ? 'pod' : (defaultScope ?? 'global')))
  const [target, setTarget] = useState(existing?.target ?? pod?.name ?? '')
  const [name, setName] = useState(existing?.name ?? '')
  const [value, setValue] = useState('')
  const [multiline, setMultiline] = useState(false)
  const [description, setDescription] = useState(existing?.description ?? '')
  const [submitted, setSubmitted] = useState(false)

  useEffect(() => {
    if (existing || pod) return
    if (scope === 'machine' && !target) setTarget(node ?? '')
    if (scope === 'global' || scope === 'project') setTarget('')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scope])

  const writablePods = (pods.data ?? []).filter((p) => authz.can('secrets.write', `pod:${p.name}`))
  const nameErr = !name ? 'Choose a name.' : !NAME_RE.test(name) ? "Use letters, digits, '_', '.' or '-', starting with a letter or '_'." : null
  const targetErr = scope === 'pod' && !target ? 'Choose a pod.' : scope === 'project' && !target ? 'Choose a project.' : null
  const valueErr = !value ? 'Enter a value.' : null

  const save = useMutation({
    mutationFn: () =>
      api<{ secret: SecretView }>('/secrets', {
        method: 'PUT',
        body: { scope, target: scope === 'global' ? '' : target, name: name.trim(), value, description: description.trim() },
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['secrets'] })
      toast.success(existing ? 'Secret updated' : 'Secret saved', existing ? 'Pods pick up the new value when they restart.' : name)
      onClose()
    },
    onError: (e) => toast.error(e, 'Could not save the secret'),
  })

  return (
    <Dialog
      open={open}
      onClose={() => !save.isPending && onClose()}
      title={existing ? `Change ${existing.name}` : 'Add secret'}
      description={existing ? 'Enter the new value. The old one is replaced.' : 'Values are encrypted on the server and never shown in lists.'}
      wide
      onSubmit={() => {
        setSubmitted(true)
        if (!nameErr && !targetErr && !valueErr) save.mutate()
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending}>
            {existing ? 'Save new value' : 'Save secret'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {!existing && !pod && (
          <div className="field">
            <span className="field__label">Scope</span>
            <Segmented<SecretScope>
              label="Scope"
              value={scope}
              onChange={setScope}
              options={(['global', 'machine', 'project', 'pod'] as const)
                .filter((k) => k === 'pod' || (k === 'project' ? projectTargets.length > 0 : authz.can('secrets.write')))
                .map((k) => ({ key: k, label: SCOPE_INFO[k].label }))}
            />
            <div className="field__hint">{SCOPE_INFO[scope].description}</div>
          </div>
        )}
        {!existing && !pod && scope === 'pod' && (
          <Field label="Pod" error={submitted ? targetErr : null}>
            <Select value={target} onChange={(e) => setTarget(e.target.value)}>
              <option value="">Choose a pod…</option>
              {writablePods.map((p) => (
                <option key={p.name} value={p.name}>
                  {p.name}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {!existing && !pod && scope === 'project' && (
          <Field label="Project" hint="A whole project, or one environment (that wins over the project's value)." error={submitted ? targetErr : null}>
            <Select value={target} onChange={(e) => setTarget(e.target.value)}>
              <option value="">Choose…</option>
              {projectTargets.map((t) => (
                <option key={t} value={t}>
                  {t.includes('/') ? `${t.replace('/', ' → ')} only` : `${t} (every environment)`}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {!existing && !pod && scope === 'machine' && nodes.data && nodes.data.length > 1 && (
          <Field label="Server">
            <Select value={target} onChange={(e) => setTarget(e.target.value)}>
              {nodes.data.map((n) => (
                <option key={n.id} value={n.id}>
                  {n.name}
                  {n.self ? ' (this server)' : ''}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {!existing && (
          <Field label="Name" hint="Pods refer to the secret by this name, e.g. DATABASE_PASSWORD." error={submitted ? nameErr : null}>
            <Input mono autoFocus autoComplete="off" spellCheck={false} value={name} onChange={(e) => setName(e.target.value.replace(/\s/g, '_'))} />
          </Field>
        )}
        <div className="field">
          <div className="row row--between">
            <label className="field__label" htmlFor="secret-value">
              Value
            </label>
            <Switch checked={multiline} onChange={setMultiline} label={<span className="muted" style={{ fontSize: 13, fontWeight: 450 }}>Multi-line</span>} />
          </div>
          {multiline ? (
            <Textarea id="secret-value" className="input--mono" rows={6} spellCheck={false} value={value} onChange={(e) => setValue(e.target.value)} autoFocus={!!existing} />
          ) : (
            <PasswordInput id="secret-value" mono autoComplete="new-password" value={value} onChange={(e) => setValue(e.target.value)} autoFocus={!!existing} />
          )}
          {submitted && valueErr && <div className="field__error">{valueErr}</div>}
        </div>
        <Field label="Description" optional>
          <Input value={description} onChange={(e) => setDescription(e.target.value)} placeholder="What it’s for" />
        </Field>
      </div>
    </Dialog>
  )
}

