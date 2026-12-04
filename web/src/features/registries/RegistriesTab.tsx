import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Checkbox, Dialog, EmptyState, Field, Input, Panel, Table, useConfirm, useToast, type Column } from '../../components'
import { IconAdd, IconCheck, IconEdit, IconLock, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'

interface Registry {
  host: string
  username?: string
  insecure?: boolean
  description?: string
  updatedAt: string
}

interface TestResult {
  ok: boolean
  image: string
  host: string
  digest?: string
  login: 'stored' | 'given' | 'anonymous'
  message?: string
}

const KEY = ['registries'] as const

/** Hints per well-known registry: what to use as username and password. */
const HINTS: Record<string, string> = {
  'ghcr.io': 'GitHub: your user name and a personal access token (classic) with read:packages.',
  'docker.io': 'Docker Hub: your user name and an access token (Account settings → Personal access tokens).',
  'registry.gitlab.com': 'GitLab: a deploy token (its username and token) with read_registry.',
  'quay.io': 'Quay: a robot account name and its token.',
}

/** Settings → Registries: logins for private container images. */
export function RegistriesTab() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [editing, setEditing] = useState<Registry | 'new' | null>(null)
  const [testing, setTesting] = useState(false)
  const q = useQuery({ queryKey: KEY, queryFn: () => api<{ registries: Registry[] }>('/registries') })

  const remove = (g: Registry) =>
    confirm({
      title: `Remove the login for ${g.host}?`,
      description: 'Pods that are already running keep running. New pods, and pods moving to another server, can no longer pull private images from it.',
      confirmLabel: 'Remove login',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/registries/${encodeURIComponent(g.host)}`, { method: 'DELETE' })
        qc.invalidateQueries({ queryKey: KEY })
        toast.success(`Removed the login for ${g.host}`)
      },
    })

  const cols: Column<Registry>[] = [
    { key: 'host', header: 'Registry', primary: true, render: (g) => <span className="mono">{g.host}</span> },
    {
      key: 'user',
      header: 'Login',
      render: (g) => (
        <span className="row" style={{ ['--gap' as string]: '6px', display: 'inline-flex' }}>
          {g.username ? <span className="mono">{g.username}</span> : <span className="muted">none</span>}
          {g.insecure && <Badge tone="warning">plain HTTP</Badge>}
        </span>
      ),
    },
    { key: 'desc', header: 'Note', hideOnMobile: true, render: (g) => <span className="muted">{g.description || '—'}</span> },
    { key: 'changed', header: 'Changed', hideOnMobile: true, render: (g) => <span className="muted">{relativeTime(g.updatedAt)}</span> },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (g) => (
        <span className="row" style={{ ['--gap' as string]: '4px', display: 'inline-flex' }}>
          <Button size="sm" variant="ghost" icon={IconEdit} iconOnly aria-label={`Edit ${g.host}`} onClick={() => setEditing(g)} />
          <Button size="sm" variant="ghost" icon={IconTrash} iconOnly aria-label={`Remove ${g.host}`} onClick={() => remove(g)} />
        </span>
      ),
    },
  ]

  return (
    <div className="stack">
      <Panel
        flush
        title="Registry logins"
        description="Pods pull public images without a login. For private images, add the registry's login here. It is encrypted and used on every server."
        actions={
          <div className="row" style={{ ['--gap' as string]: '8px' }}>
            <Button icon={IconCheck} onClick={() => setTesting(true)}>
              Check an image
            </Button>
            <Button variant="primary" icon={IconAdd} onClick={() => setEditing('new')}>
              Add login
            </Button>
          </div>
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load registry logins" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Registry logins"
            columns={cols}
            rows={q.data?.registries}
            loading={q.isPending}
            rowKey={(g) => g.host}
            empty={
              <EmptyState
                compact
                icon={IconLock}
                title="No registry logins"
                description="Add one for GHCR, Docker Hub, GitLab or your own registry to run private images."
              />
            }
          />
        )}
      </Panel>
      {editing && <LoginDialog existing={editing === 'new' ? undefined : editing} onClose={() => setEditing(null)} />}
      {testing && <TestDialog onClose={() => setTesting(false)} />}
      {confirmNode}
    </div>
  )
}

function LoginDialog({ existing, onClose }: { existing?: Registry; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [host, setHost] = useState(existing?.host ?? '')
  const [username, setUsername] = useState(existing?.username ?? '')
  const [secret, setSecret] = useState('')
  const [description, setDescription] = useState(existing?.description ?? '')
  const [insecure, setInsecure] = useState(existing?.insecure ?? false)
  const [image, setImage] = useState('')
  const [check, setCheck] = useState<TestResult | null>(null)

  const save = useMutation({
    mutationFn: async () => {
      setCheck(null)
      if (image.trim()) {
        const t = await api<TestResult>('/registries/test', { method: 'POST', body: { image: image.trim(), username, secret, host, insecure } })
        setCheck(t)
        if (!t.ok) throw new Error('The check failed, so the login was not saved.')
      }
      return api<{ registry: Registry }>('/registries', { method: 'PUT', body: { host, username, secret, insecure, description } })
    },
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: KEY })
      toast.success(`Saved the login for ${r.registry.host}`)
      onClose()
    },
  })
  const hint = HINTS[host.trim().toLowerCase()]
  const hasSavedSecret = !!existing?.username
  const valid = host.trim() !== '' && (username.trim() === '' ? insecure : secret !== '' || hasSavedSecret)

  return (
    <Dialog
      open
      onClose={() => !save.isPending && onClose()}
      title={existing ? `Login for ${existing.host}` : 'Add a registry login'}
      onSubmit={() => valid && save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={!valid} loading={save.isPending}>
            {image.trim() ? 'Check and save' : 'Save login'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {save.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {check && !check.ok ? check.message : errorMessage(save.error)}
          </Callout>
        )}
        <Field label="Registry" hint="The host part of the image name: ghcr.io, docker.io, registry.gitlab.com, registry.example.com:5000.">
          <Input mono value={host} onChange={(e) => setHost(e.target.value)} placeholder="ghcr.io" disabled={!!existing} autoFocus={!existing} />
        </Field>
        {hint && (
          <p className="muted" style={{ margin: 0, fontSize: 13 }}>
            {hint}
          </p>
        )}
        <Field label="Username" optional={insecure}>
          <Input mono value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" autoFocus={!!existing} />
        </Field>
        <Field
          label="Password or access token"
          optional={hasSavedSecret || (insecure && !username)}
          hint={hasSavedSecret ? 'Leave empty to keep the saved one.' : 'Prefer a read-only token over your account password.'}
        >
          <Input mono type="password" value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="new-password" />
        </Field>
        <Checkbox
          checked={insecure}
          onChange={setInsecure}
          label="Plain HTTP, no TLS"
          description="Only for a registry on your own private network. The login, if any, is then sent unencrypted."
        />
        <Field label="Note" optional>
          <Input value={description} onChange={(e) => setDescription(e.target.value)} placeholder="CI deploy token, expires in March" />
        </Field>
        <Field label="Check with an image" optional hint="Cloudify asks the registry for this image with the login before saving. Nothing is downloaded.">
          <Input mono value={image} onChange={(e) => setImage(e.target.value)} placeholder={`${host.trim() || 'ghcr.io'}/owner/app:latest`} />
        </Field>
      </div>
    </Dialog>
  )
}

function TestDialog({ onClose }: { onClose: () => void }) {
  const [image, setImage] = useState('')
  const t = useMutation({ mutationFn: () => api<TestResult>('/registries/test', { method: 'POST', body: { image: image.trim() } }) })
  const res = t.data
  return (
    <Dialog
      open
      onClose={onClose}
      title="Check an image"
      description="Asks the registry for the image the way a pod would, with the saved login if there is one. Nothing is downloaded."
      onSubmit={() => image.trim() && t.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Close
          </Button>
          <Button type="submit" variant="primary" disabled={!image.trim()} loading={t.isPending}>
            Check
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label="Image">
          <Input mono value={image} onChange={(e) => setImage(e.target.value)} placeholder="ghcr.io/owner/app:latest" autoFocus />
        </Field>
        {t.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(t.error)}
          </Callout>
        )}
        {res &&
          (res.ok ? (
            <Callout tone="success" icon={IconCheck} title="Pods can pull this image">
              <span className="mono" style={{ fontSize: 12.5, wordBreak: 'break-all' }}>
                {res.image} → {res.digest}
              </span>
              <div className="muted" style={{ fontSize: 12.5 }}>
                {res.login === 'stored' ? `Used the saved login for ${res.host}.` : 'No login needed: the image is public.'}
              </div>
            </Callout>
          ) : (
            <Callout
              tone="danger"
              icon={IconWarning}
              title={res.login === 'stored' ? `Failed with the saved login for ${res.host}` : `Failed without a login (none saved for ${res.host})`}
            >
              {res.message}
            </Callout>
          ))}
      </div>
    </Dialog>
  )
}
