import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router'
import { Badge, Button, Callout, EmptyState, Input, Menu, PageHeader, Panel, Segmented, Table, useToast, type Column } from '../components'
import { IconDeploy, IconMore, IconPlay, IconPods, IconRestart, IconSearch, IconStop, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { formatCPU, formatMB, isProblem, podPath, usePodAction, usePods } from '../lib/pods'
import { useAuthz } from '../lib/session'
import type { Pod } from '../lib/workloads'
import { IsolationBadge, PhaseBadge, PodGlyph } from '../features/pods/bits'

type Filter = 'all' | 'running' | 'stopped' | 'problems'

export function Pods() {
  const pods = usePods()
  const authz = useAuthz()
  const navigate = useNavigate()
  const toast = useToast()
  const action = usePodAction()
  const [q, setQ] = useState('')
  const [filter, setFilter] = useState<Filter>('all')
  const canCreate = authz.can('pods.create')
  // Pods whose registry has a newer image.
  const images = useQuery({
    queryKey: ['images'],
    queryFn: () => api<{ images: { pod: string; available: boolean }[] }>('/images'),
    refetchInterval: 60_000,
  })
  const newer = new Set((images.data?.images ?? []).filter((i) => i.available).map((i) => i.pod))

  const list = pods.data ?? []
  const counts = useMemo(
    () => ({
      running: list.filter((p) => p.status.phase === 'running').length,
      stopped: list.filter((p) => p.desired === 'stopped').length,
      problems: list.filter(isProblem).length,
    }),
    [list],
  )
  const rows = list.filter((p) => {
    if (q && !`${p.name} ${p.image} ${p.nodeName ?? ''} ${p.template ?? ''}`.toLowerCase().includes(q.toLowerCase())) return false
    if (filter === 'running') return p.status.phase === 'running'
    if (filter === 'stopped') return p.desired === 'stopped'
    if (filter === 'problems') return isProblem(p)
    return true
  })

  const run = (p: Pod, a: 'start' | 'stop' | 'restart') =>
    action.mutate(
      { id: p.name, action: a },
      { onError: (e) => toast.error(e, `Could not ${a} ${p.name}`) },
    )

  const columns: Column<Pod>[] = [
    {
      key: 'name',
      header: 'Pod',
      primary: true,
      render: (p) => (
        <div className="row" style={{ flexWrap: 'nowrap', ['--gap' as string]: '12px' }}>
          <PodGlyph pod={p} />
          <div style={{ minWidth: 0 }}>
            <Link to={podPath(p.name)} className="list-link">
              <span className="list__title truncate" style={{ display: 'block' }}>
                {p.name}
              </span>
            </Link>
            <div className="row" style={{ ['--gap' as string]: '6px', flexWrap: 'nowrap' }}>
              <span className="mono muted truncate" style={{ fontSize: 12, maxWidth: 320 }}>
                {p.image}
              </span>
              {newer.has(p.name) && (
                <span title="A newer image is available in the registry">
                  <Badge tone="accent">update</Badge>
                </span>
              )}
              {(p.replicas ?? 0) > 1 && !p.surge && <Badge>{p.replicas} copies</Badge>}
              {p.surge && <Badge tone="accent">updating</Badge>}
              {p.replicaOf && <Badge>copy of {p.replicaOf}</Badge>}
            </div>
          </div>
        </div>
      ),
    },
    { key: 'status', header: 'Status', render: (p) => <PhaseBadge pod={p} /> },
    {
      key: 'node',
      header: 'Server',
      render: (p) => <span className={p.nodeOnline === false ? 'subtle' : undefined}>{p.nodeName || p.node}</span>,
    },
    { key: 'iso', header: 'Isolation', hideOnMobile: true, render: (p) => <IsolationBadge isolation={p.isolation} /> },
    {
      key: 'res',
      header: 'Resources',
      hideOnMobile: true,
      render: (p) => (
        <span className="muted tnum">
          {formatCPU(p.cpu)}, {p.memoryMB ? formatMB(p.memoryMB) : 'no memory cap'}
        </span>
      ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (p) => {
        const res = `pod:${p.name}`
        if (!authz.can('pods.manage', res)) return null
        const stopped = p.desired === 'stopped'
        return (
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${p.name}`} />}
            items={[
              { label: 'Start', icon: IconPlay, onSelect: () => run(p, 'start'), hidden: !stopped },
              { label: 'Stop', icon: IconStop, onSelect: () => run(p, 'stop'), hidden: stopped },
              { label: 'Restart', icon: IconRestart, onSelect: () => run(p, 'restart'), hidden: stopped },
            ]}
          />
        )
      },
    },
  ]

  return (
    <>
      <PageHeader
        title="Pods"
        description="Containers and virtual machines running on your servers."
        actions={
          canCreate && (
            <Button variant="primary" icon={IconDeploy} onClick={() => navigate('/deploy')}>
              Deploy
            </Button>
          )
        }
      />
      {pods.isError && (
        <Callout tone="danger" icon={IconWarning} className="mb-16">
          {errorMessage(pods.error)}
        </Callout>
      )}
      {list.length > 0 && (
        <div className="toolbar">
          <div className="input-wrap toolbar__search">
            <span className="input-wrap__icon">
              <IconSearch size={18} />
            </span>
            <Input placeholder="Search pods" value={q} onChange={(e) => setQ(e.target.value)} aria-label="Search pods" />
          </div>
          <Segmented<Filter>
            label="Filter pods"
            value={filter}
            onChange={setFilter}
            options={[
              { key: 'all', label: `All ${list.length}` },
              { key: 'running', label: `Running ${counts.running}` },
              { key: 'stopped', label: `Stopped ${counts.stopped}` },
              ...(counts.problems ? [{ key: 'problems' as const, label: `Needs attention ${counts.problems}` }] : []),
            ]}
          />
        </div>
      )}
      <Panel flush>
        <Table
          caption="Pods"
          columns={columns}
          rows={pods.data ? rows : undefined}
          loading={pods.isPending}
          rowKey={(p) => p.name}
          onRowClick={(p) => navigate(podPath(p.name))}
          empty={
            list.length === 0 ? (
              <EmptyState
                icon={IconPods}
                title={canCreate ? 'No pods yet' : 'No pods shared with you'}
                description={
                  canCreate
                    ? 'Deploy a Minecraft server, a website or a database from a template, or start any container image.'
                    : 'When someone gives you access to a pod, it shows up here.'
                }
                actions={
                  canCreate && (
                    <Button variant="primary" icon={IconDeploy} onClick={() => navigate('/deploy')}>
                      Deploy something
                    </Button>
                  )
                }
              />
            ) : (
              <EmptyState compact icon={IconSearch} title="No pods match" description="Try another search or filter." />
            )
          }
        />
      </Panel>
    </>
  )
}
