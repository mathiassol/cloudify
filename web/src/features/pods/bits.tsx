import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { cx } from '../../components'
import {
  IconPods as IconBox,
  IconCpu,
  IconGame,
  IconData,
  IconCode,
  IconSystem as IconMonitor,
  IconEndpoints as IconGlobe,
  IconShield,
  type IconComponent,
} from '../../icons'
import { api } from '../../lib/api'
import { ISOLATION, phaseInfo, podPath, POLL_MS, wk } from '../../lib/pods'
import type { Isolation, Pod, PodStats } from '../../lib/workloads'

/** Phase pill; the status message shows on hover and to screen readers. */
export function PhaseBadge({ pod, large }: { pod: Pick<Pod, 'status' | 'desired'>; large?: boolean }) {
  const info = phaseInfo(pod)
  const msg = pod.status?.message
  return (
    <span
      className={cx('phase', `phase--${info.tone}`, info.busy && 'phase--busy', large && 'phase--lg')}
      title={msg || undefined}
    >
      <span className="phase__dot" aria-hidden />
      {info.label}
      {msg && <span className="sr-only">: {msg}</span>}
    </span>
  )
}

export function IsolationBadge({ isolation }: { isolation: Isolation }) {
  const i = ISOLATION[isolation] ?? ISOLATION.container
  return (
    <span className="badge" title={`${i.label} (${i.tech})`}>
      {isolation === 'sandbox' && <IconShield size={13} />}
      {isolation === 'vm' && <IconCpu size={13} />}
      {i.short}
    </span>
  )
}

/** Icon for a pod: template icon when it came from one, else by isolation. */
export function podIcon(pod: Pick<Pod, 'template' | 'isolation' | 'image'>): IconComponent {
  const t = pod.template ?? ''
  if (t.startsWith('minecraft') || /minecraft/.test(pod.image)) return IconGame
  if (/postgres|redis|mysql|mariadb|mongo/.test(t + pod.image)) return IconData
  if (/static-site|nginx|caddy/.test(t + pod.image)) return IconGlobe
  if (/node-app|python-app/.test(t)) return IconCode
  if (pod.isolation === 'vm') return IconCpu
  if (/ubuntu/.test(t)) return IconMonitor
  return IconBox
}

export function templateIcon(name: string): IconComponent {
  switch (name) {
    case 'game':
      return IconGame
    case 'data':
      return IconData
    case 'code':
      return IconCode
    case 'global':
      return IconGlobe
    case 'monitor':
      return IconMonitor
    case 'cpu':
      return IconCpu
    default:
      return IconBox
  }
}

export function PodGlyph({ pod, size = 36 }: { pod: Pick<Pod, 'template' | 'isolation' | 'image'>; size?: number }) {
  const Icon = podIcon(pod)
  return (
    <span className="pod-glyph" style={{ width: size, height: size }}>
      <Icon size={Math.round(size * 0.55)} />
    </span>
  )
}

export interface StatSample {
  t: number
  cpuPct: number
  mem: number
  memLimit?: number
  pids?: number
}

/**
 * Polls /stats while mounted and the tab is visible, deriving CPU % from
 * consecutive cumulative cpuSeconds samples. Keeps the last ~60 samples.
 */
export function usePodStats(id: string, enabled: boolean) {
  const [samples, setSamples] = useState<StatSample[]>([])
  const last = useRef<{ cpu: number; t: number } | null>(null)
  const q = useQuery({
    queryKey: wk.stats(id),
    queryFn: () => api<{ running: boolean; stats?: PodStats }>(`${podPath(id)}/stats`),
    enabled,
    refetchInterval: POLL_MS,
    staleTime: 0,
    retry: false,
  })
  const data = q.data
  useEffect(() => {
    if (!data?.running || !data.stats) {
      last.current = null
      return
    }
    const s = data.stats
    const t = new Date(s.time).getTime() || Date.now()
    const prev = last.current
    if (prev && t <= prev.t) return
    let cpuPct = 0
    if (prev && t > prev.t) cpuPct = Math.max(0, ((s.cpuSeconds - prev.cpu) / ((t - prev.t) / 1000)) * 100)
    last.current = { cpu: s.cpuSeconds, t }
    if (!prev) return // first sample only primes the CPU baseline
    setSamples((l) => [...l.slice(-59), { t, cpuPct, mem: s.memoryBytes, memLimit: s.memoryLimit, pids: s.pids }])
  }, [data])
  useEffect(() => {
    if (!enabled) setSamples([])
  }, [enabled])
  return { samples, running: data?.running ?? false, latest: data?.stats, error: q.error, loading: q.isPending && enabled }
}

/** Minimal area sparkline. `max` fixes the scale (e.g. memory limit). */
export function Sparkline({ values, max, height = 44, label }: { values: number[]; max?: number; height?: number; label: string }) {
  const w = 240
  const h = height
  const top = Math.max(max ?? 0, ...values, 1e-9)
  const n = Math.max(values.length, 2)
  const pts = values.map((v, i) => [(i / (n - 1)) * w, h - 2 - (v / top) * (h - 4)] as const)
  const line = pts.map(([x, y], i) => `${i ? 'L' : 'M'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ')
  const area = pts.length ? `${line} L${pts[pts.length - 1][0].toFixed(1)},${h} L0,${h} Z` : ''
  return (
    <svg className="spark" viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" role="img" aria-label={label} style={{ height }}>
      {pts.length > 1 ? (
        <>
          <path className="spark__area" d={area} />
          <path className="spark__line" d={line} vectorEffect="non-scaling-stroke" />
        </>
      ) : (
        <line className="spark__base" x1="0" x2={w} y1={h - 1} y2={h - 1} vectorEffect="non-scaling-stroke" />
      )}
    </svg>
  )
}

/** Template notes: joins hard-wrapped lines into paragraphs and renders `code`. */
export function Notes({ text, className }: { text: string; className?: string }) {
  const paras = text
    .trim()
    .split(/\n\s*\n/)
    .map((p) => p.replace(/\s*\n\s*/g, ' '))
  return (
    <div className={cx('notes', className)}>
      {paras.map((p, i) => (
        <p key={i}>
          {p.split(/(`[^`]+`)/).map((part, j) =>
            part.startsWith('`') && part.endsWith('`') && part.length > 2 ? <code key={j}>{part.slice(1, -1)}</code> : part,
          )}
        </p>
      ))}
    </div>
  )
}
