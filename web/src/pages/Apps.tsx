import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Dialog,
  EmptyState,
  Field,
  Input,
  PageHeader,
  Panel,
  Segmented,
  Skeleton,
  Table,
  useConfirm,
  useToast,
  type Column,
} from '../components'
import { IconAdd, IconRefresh, IconSearch, IconTrash, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { relativeTime } from '../lib/format'
import { useAuthz } from '../lib/session'
import { appKey, ck, needs, type CatalogApp, type CatalogList, type CatalogSource } from '../lib/catalog'

/** Apps: the catalog of ready-made apps. */
export function Apps() {
  const authz = useAuthz()
  const navigate = useNavigate()
  const [q, setQ] = useState('')
  const [category, setCategory] = useState('all')
  const [open, setOpen] = useState<CatalogApp | null>(null)
  const list = useQuery({ queryKey: ck.all, queryFn: () => api<CatalogList>('/catalog') })
  const apps = list.data?.apps ?? []
  const categories = useMemo(() => (list.data?.categories ?? []).filter((c) => apps.some((a) => a.category === c)), [list.data, apps])
  const shown = apps.filter((a) => {
    if (category !== 'all' && a.category !== category) return false
    if (!q) return true
    return `${a.id} ${a.name} ${a.description} ${(a.tags ?? []).join(' ')}`.toLowerCase().includes(q.toLowerCase())
  })
  const canDeploy = authz.can('pods.create')

  return (
    <>
      <PageHeader
        title="Apps"
        description="Ready-made apps. Pick one, answer a few questions, and it runs as a project: every service a pod, with health checks and backups that know where its data is."
      />
      <div className="toolbar">
        <div className="input-wrap toolbar__search">
          <span className="input-wrap__icon">
            <IconSearch size={18} />
          </span>
          <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="Search apps" aria-label="Search apps" />
        </div>
        <Segmented
          label="Category"
          value={category}
          onChange={setCategory}
          options={[{ key: 'all', label: 'All' }, ...categories.map((c) => ({ key: c, label: c }))]}
        />
      </div>
      {list.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(list.error)}
        </Callout>
      ) : list.isPending ? (
        <div className="tpl-grid">
          {[0, 1, 2, 3, 4, 5].map((i) => (
            <div key={i} className="tpl-card" aria-hidden>
              <Skeleton width={40} height={40} radius={12} />
              <Skeleton width="60%" />
              <Skeleton width="90%" height={12} />
            </div>
          ))}
        </div>
      ) : shown.length === 0 ? (
        <Panel>
          <EmptyState icon={IconSearch} title="No apps match" description="Try another word or category, or add a community catalog below." />
        </Panel>
      ) : (
        <div className="tpl-grid">
          {shown.map((a) => (
            <button key={appKey(a)} type="button" className="tpl-card" onClick={() => setOpen(a)}>
              <span className="tpl-card__icon" style={{ fontSize: 22 }} aria-hidden>
                {a.icon || a.name.slice(0, 1)}
              </span>
              <span className="tpl-card__name">
                {a.name}
                {a.source !== 'builtin' && <Badge>Community</Badge>}
                {a.error && <Badge tone="danger">Invalid</Badge>}
              </span>
              <span className="tpl-card__desc">{a.description}</span>
              <span className="muted" style={{ fontSize: 12 }}>
                {a.category} · {needs(a)}
              </span>
            </button>
          ))}
        </div>
      )}
      {authz.can('settings.manage') && <SourcesPanel sources={list.data?.sources ?? []} />}
      {open && (
        <AppDialog
          app={open}
          canDeploy={canDeploy}
          onClose={() => setOpen(null)}
          onDeploy={() => navigate(`/deploy?compose=1&app=${encodeURIComponent(appKey(open))}`)}
        />
      )}
    </>
  )
}

function AppDialog({ app, canDeploy, onClose, onDeploy }: { app: CatalogApp; canDeploy: boolean; onClose: () => void; onDeploy: () => void }) {
  return (
    <Dialog
      open
      onClose={onClose}
      title={`${app.icon ?? ''} ${app.name}`.trim()}
      description={app.description}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Close
          </Button>
          {canDeploy && !app.error && (
            <Button variant="primary" onClick={onDeploy}>
              Deploy
            </Button>
          )}
        </>
      }
    >
      <div className="stack">
        {app.error && (
          <Callout tone="danger" icon={IconWarning} title="This app cannot be deployed">
            {app.error}
          </Callout>
        )}
        <dl className="kv kv--stacked">
          <dt>Category</dt>
          <dd>{app.category}</dd>
          <dt>Needs about</dt>
          <dd>{needs(app) || 'Little'}</dd>
          {app.website && (
            <>
              <dt>Website</dt>
              <dd>
                <a href={app.website} target="_blank" rel="noreferrer">
                  {app.website.replace(/^https?:\/\//, '')}
                </a>
              </dd>
            </>
          )}
          {!!app.variables?.length && (
            <>
              <dt>You will be asked for</dt>
              <dd>{app.variables.map((v) => v.label + (v.generate ? ' (generated)' : '')).join(', ')}</dd>
            </>
          )}
          <dt>From</dt>
          <dd>{app.source === 'builtin' ? 'The built-in catalog' : 'A community catalog'}</dd>
        </dl>
        {app.notes && (
          <p className="muted" style={{ margin: 0, fontSize: 13, whiteSpace: 'pre-line' }}>
            {app.notes}
          </p>
        )}
      </div>
    </Dialog>
  )
}

function SourcesPanel({ sources }: { sources: CatalogSource[] }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [adding, setAdding] = useState(false)
  const refresh = () => qc.invalidateQueries({ queryKey: ck.all })
  const sync = useMutation({
    mutationFn: (s: CatalogSource) => api<{ source: CatalogSource }>(`/catalog/sources/${s.id}/sync`, { method: 'POST' }),
    onSuccess: (r) => {
      refresh()
      if (r.source.error) toast.error(new Error(r.source.error), `Could not update ${r.source.name}`)
      else toast.success(`${r.source.name}: ${r.source.apps} apps`)
    },
    onError: (e) => toast.error(e),
  })
  const cols: Column<CatalogSource>[] = [
    {
      key: 'name',
      header: 'Catalog',
      primary: true,
      render: (s) => (
        <div style={{ minWidth: 0 }}>
          <div style={{ fontWeight: 550 }}>{s.name}</div>
          <div className="muted mono truncate" style={{ fontSize: 12 }}>
            {s.url}
            {s.ref ? `@${s.ref}` : ''}
          </div>
        </div>
      ),
    },
    { key: 'apps', header: 'Apps', render: (s) => (s.error ? <Badge tone="danger">{s.error.slice(0, 60)}</Badge> : <span className="tnum">{s.apps}</span>) },
    { key: 'synced', header: 'Updated', hideOnMobile: true, render: (s) => <span className="muted">{relativeTime(s.syncedAt)}</span> },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (s) => (
        <span className="row" style={{ ['--gap' as string]: '4px', display: 'inline-flex' }}>
          <Button
            size="sm"
            variant="ghost"
            icon={IconRefresh}
            iconOnly
            aria-label={`Update ${s.name}`}
            loading={sync.isPending && sync.variables?.id === s.id}
            onClick={() => sync.mutate(s)}
          />
          <Button
            size="sm"
            variant="ghost"
            icon={IconTrash}
            iconOnly
            aria-label={`Remove ${s.name}`}
            onClick={() =>
              confirm({
                title: `Remove ${s.name}?`,
                description: 'Its apps leave the catalog. Apps already deployed from it keep running.',
                confirmLabel: 'Remove catalog',
                variant: 'danger',
                onConfirm: async () => {
                  await api(`/catalog/sources/${s.id}`, { method: 'DELETE' })
                  refresh()
                },
              })
            }
          />
        </span>
      ),
    },
  ]
  return (
    <div style={{ marginTop: 36 }}>
      <Panel
        flush
        title="Community catalogs"
        description="Add more apps from a Git repository with an apps/<id>/app.yaml per app. They are fetched again every day."
        actions={
          <Button icon={IconAdd} onClick={() => setAdding(true)}>
            Add catalog
          </Button>
        }
      >
        <Table
          caption="Community catalogs"
          columns={cols}
          rows={sources}
          rowKey={(s) => s.id}
          empty={<p className="muted pad-x">Only the built-in catalog so far.</p>}
        />
      </Panel>
      {adding && <AddSourceDialog onClose={() => setAdding(false)} onAdded={refresh} />}
      {confirmNode}
    </div>
  )
}

function AddSourceDialog({ onClose, onAdded }: { onClose: () => void; onAdded: () => void }) {
  const [url, setUrl] = useState('')
  const [ref, setRef] = useState('')
  const add = useMutation({
    mutationFn: () => api<{ source: CatalogSource }>('/catalog/sources', { method: 'POST', body: { url: url.trim(), ref: ref.trim() } }),
    onSuccess: (r) => {
      onAdded()
      if (!r.source.error) onClose()
    },
  })
  const result = add.data?.source
  return (
    <Dialog
      open
      onClose={() => !add.isPending && onClose()}
      title="Add a community catalog"
      description="Only add catalogs you trust: their apps run on your servers."
      onSubmit={() => url.trim() && add.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={add.isPending}>
            {result?.error ? 'Close' : 'Cancel'}
          </Button>
          <Button type="submit" variant="primary" loading={add.isPending} disabled={!url.trim()}>
            Add catalog
          </Button>
        </>
      }
    >
      <div className="stack">
        {(add.isError || result?.error) && (
          <Callout tone="danger" icon={IconWarning}>
            {add.isError ? errorMessage(add.error) : `Added, but: ${result?.error}`}
          </Callout>
        )}
        <Field label="Repository address" hint="https:// address of a public Git repository.">
          <Input mono value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://github.com/owner/cloudify-apps" autoFocus />
        </Field>
        <Field label="Branch or tag" optional>
          <Input mono value={ref} onChange={(e) => setRef(e.target.value)} placeholder="main" />
        </Field>
      </div>
    </Dialog>
  )
}
