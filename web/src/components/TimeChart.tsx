import { useEffect, useMemo, useRef, useState } from 'react'

export interface TimePoint {
  t: number // unix seconds
  v: number
}

export interface TimeSeries {
  key: string
  label: string
  points: TimePoint[]
  /** CSS color (a token, e.g. var(--chart-1)). */
  color: string
}

const PAD = { top: 10, right: 12, bottom: 22, left: 52 }

/**
 * A small time-series chart: 2px lines (an area under a single series), a
 * recessive grid, a crosshair with a tooltip, a legend and end labels when
 * there are two series, and a data table for screen readers and checking
 * exact values.
 */
export function TimeChart({
  title,
  series,
  from,
  to,
  step,
  format,
  yMax,
  reference,
  height = 150,
}: {
  title: string
  series: TimeSeries[]
  from: number
  to: number
  step: number
  format: (v: number) => string
  /** Fixed top of the scale (e.g. 100 for percent). */
  yMax?: number
  /** A dashed line, e.g. the memory limit. */
  reference?: { value: number; label: string }
  height?: number
}) {
  const wrap = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(480)
  const [hover, setHover] = useState<number | null>(null)
  const [table, setTable] = useState(false)

  useEffect(() => {
    const el = wrap.current
    if (!el) return
    const ro = new ResizeObserver(([e]) => setWidth(Math.max(200, Math.floor(e.contentRect.width))))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const innerW = width - PAD.left - PAD.right
  const innerH = height - PAD.top - PAD.bottom
  const dataMax = Math.max(0, ...series.flatMap((s) => s.points.map((p) => p.v)))
  const top = niceMax(yMax ?? Math.max(dataMax * 1.15, reference?.value ?? 0, 1e-9))
  const x = (t: number) => PAD.left + ((t - from) / Math.max(1, to - from)) * innerW
  const y = (v: number) => PAD.top + innerH - (Math.min(v, top) / top) * innerH
  const times = useMemo(() => {
    const s = new Set<number>()
    series.forEach((se) => se.points.forEach((p) => s.add(p.t)))
    return [...s].sort((a, b) => a - b)
  }, [series])
  const empty = times.length === 0
  const single = series.length === 1

  // Lines break where points are missing (the server or pod was down).
  const paths = series.map((s) => {
    let d = ''
    let prev: TimePoint | null = null
    for (const p of s.points) {
      const gap = !prev || p.t - prev.t > step * 2.5
      d += `${gap ? 'M' : 'L'}${x(p.t).toFixed(1)},${y(p.v).toFixed(1)}`
      prev = p
    }
    return d
  })
  const area =
    single && series[0].points.length > 1
      ? segments(series[0].points, step)
          .map((seg) => `M${x(seg[0].t)},${y(0)}` + seg.map((p) => `L${x(p.t).toFixed(1)},${y(p.v).toFixed(1)}`).join('') + `L${x(seg[seg.length - 1].t)},${y(0)}Z`)
          .join('')
      : ''

  const xTicks = timeTicks(from, to, innerW < 360 ? 3 : 5)
  const span = to - from
  const hoverT = hover != null ? times[hover] : null
  const valueAt = (s: TimeSeries, t: number) => s.points.find((p) => p.t === t)

  const onMove = (e: React.PointerEvent<SVGRectElement>) => {
    if (empty) return
    const rect = e.currentTarget.getBoundingClientRect()
    const t = from + ((e.clientX - rect.left) / rect.width) * (to - from)
    let best = 0
    for (let i = 1; i < times.length; i++) if (Math.abs(times[i] - t) < Math.abs(times[best] - t)) best = i
    setHover(best)
  }

  const latest = series.map((s) => s.points[s.points.length - 1])
  return (
    <figure className="tchart" aria-label={title}>
      <figcaption className="tchart__head">
        <span className="tchart__title">{title}</span>
        {series.length > 1 && (
          <span className="tchart__legend">
            {series.map((s) => (
              <span key={s.key} className="tchart__key">
                <span className="tchart__swatch" style={{ background: s.color }} />
                {s.label}
              </span>
            ))}
          </span>
        )}
        <span className="tchart__now">
          {single && latest[0] ? format(latest[0].v) : null}
          <button type="button" className="link-btn tchart__tablebtn" onClick={() => setTable((v) => !v)} aria-pressed={table}>
            {table ? 'Chart' : 'Table'}
          </button>
        </span>
      </figcaption>
      {table ? (
        <DataTable series={series} times={times} format={format} span={span} />
      ) : (
        <div ref={wrap} className="tchart__plot" style={{ height }}>
          {empty ? (
            <div className="tchart__empty">No data for this period yet. Points are recorded every minute.</div>
          ) : (
            <svg width={width} height={height} role="img" aria-label={`${title}, latest ${latest.map((p, i) => (p ? `${series[i].label} ${format(p.v)}` : '')).join(', ')}`}>
              {[0, 0.5, 1].map((f) => (
                <g key={f}>
                  <line x1={PAD.left} x2={width - PAD.right} y1={y(top * f)} y2={y(top * f)} className="tchart__grid" />
                  <text x={PAD.left - 6} y={y(top * f)} className="tchart__ylabel" textAnchor="end" dominantBaseline="middle">
                    {format(top * f)}
                  </text>
                </g>
              ))}
              {xTicks.map((t) => (
                <text key={t} x={x(t)} y={height - 6} className="tchart__xlabel" textAnchor="middle">
                  {tickLabel(t, span)}
                </text>
              ))}
              {reference && reference.value <= top && (
                <g>
                  <line x1={PAD.left} x2={width - PAD.right} y1={y(reference.value)} y2={y(reference.value)} className="tchart__ref" />
                  <text x={width - PAD.right} y={y(reference.value) - 4} className="tchart__reflabel" textAnchor="end">
                    {reference.label}
                  </text>
                </g>
              )}
              {area && <path d={area} fill={series[0].color} opacity={0.12} />}
              {paths.map((d, i) => (
                <path key={series[i].key} d={d} fill="none" stroke={series[i].color} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
              ))}
              {series.length > 1 &&
                latest.map(
                  (p, i) =>
                    p && (
                      <text key={series[i].key} x={Math.min(x(p.t) + 4, width - 2)} y={y(p.v)} className="tchart__endlabel" dominantBaseline="middle" textAnchor={x(p.t) + 40 > width ? 'end' : 'start'}>
                        {series[i].label}
                      </text>
                    ),
                )}
              {hoverT != null && (
                <g>
                  <line x1={x(hoverT)} x2={x(hoverT)} y1={PAD.top} y2={PAD.top + innerH} className="tchart__cross" />
                  {series.map((s) => {
                    const p = valueAt(s, hoverT)
                    return p ? <circle key={s.key} cx={x(p.t)} cy={y(p.v)} r={4} fill={s.color} className="tchart__dot" /> : null
                  })}
                </g>
              )}
              <rect
                x={PAD.left}
                y={PAD.top}
                width={innerW}
                height={innerH}
                fill="transparent"
                onPointerMove={onMove}
                onPointerLeave={() => setHover(null)}
                style={{ cursor: 'crosshair' }}
              />
            </svg>
          )}
          {hoverT != null && (
            <div className="tchart__tip" style={{ left: Math.min(Math.max(x(hoverT) + 10, 0), width - 170), top: 4 }}>
              <div className="tchart__tiptime">{new Date(hoverT * 1000).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}</div>
              {series.map((s) => {
                const p = valueAt(s, hoverT)
                return (
                  <div key={s.key} className="tchart__tiprow">
                    <span className="tchart__swatch" style={{ background: s.color }} />
                    <span className="grow">{s.label}</span>
                    <span className="tnum">{p ? format(p.v) : '–'}</span>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}
    </figure>
  )
}

function DataTable({ series, times, format, span }: { series: TimeSeries[]; times: number[]; format: (v: number) => string; span: number }) {
  // Newest first, at most 60 rows (every n-th point).
  const every = Math.max(1, Math.ceil(times.length / 60))
  const rows = times.filter((_, i) => (times.length - 1 - i) % every === 0).reverse()
  return (
    <div className="tchart__table">
      <table className="table">
        <thead>
          <tr>
            <th>Time</th>
            {series.map((s) => (
              <th key={s.key} style={{ textAlign: 'right' }}>
                {s.label}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((t) => (
            <tr key={t}>
              <td className="muted">{tickLabel(t, span, true)}</td>
              {series.map((s) => {
                const p = s.points.find((q) => q.t === t)
                return (
                  <td key={s.key} className="tnum" style={{ textAlign: 'right' }}>
                    {p ? format(p.v) : '–'}
                  </td>
                )
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function segments(points: TimePoint[], step: number): TimePoint[][] {
  const out: TimePoint[][] = []
  for (const p of points) {
    const last = out[out.length - 1]
    if (!last || p.t - last[last.length - 1].t > step * 2.5) out.push([p])
    else last.push(p)
  }
  return out
}

/** Rounds a scale maximum up to 1, 2, 2.5 or 5 times a power of ten. */
function niceMax(v: number): number {
  if (v <= 0) return 1
  const p = Math.pow(10, Math.floor(Math.log10(v)))
  for (const m of [1, 2, 2.5, 5, 10]) if (m * p >= v) return m * p
  return 10 * p
}

function timeTicks(from: number, to: number, n: number): number[] {
  const span = to - from
  const steps = [300, 900, 1800, 3600, 3 * 3600, 6 * 3600, 12 * 3600, 86400, 2 * 86400, 7 * 86400]
  const step = steps.find((s) => span / s <= n) ?? 7 * 86400
  const offset = new Date().getTimezoneOffset() * 60
  const out: number[] = []
  // Align ticks to local time boundaries.
  for (let t = Math.ceil((from - offset) / step) * step + offset; t <= to; t += step) out.push(t)
  return out
}

function tickLabel(t: number, span: number, full = false): string {
  const d = new Date(t * 1000)
  if (span <= 2 * 86400 && !full) return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
  if (full) return d.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
  return d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
}
