import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button, Input, Segmented, Select, Switch, cx } from '../../components'
import { IconChevronDown, IconDownload, IconRefresh, IconSearch, IconTrash } from '../../icons'
import { API_BASE, api, errorMessage } from '../../lib/api'
import { downloadText } from '../../lib/format'
import { podPath } from '../../lib/pods'
import { useAuthz } from '../../lib/session'
import type { Pod } from '../../lib/workloads'
import { AnsiLine } from './ansi'

const MAX_LINES = 5000

type StreamState = 'connecting' | 'live' | 'ended' | 'error'

/** Live output, or a search through the stored history. */
export function LogsTab({ pod }: { pod: Pod }) {
  const [mode, setMode] = useState<'live' | 'search'>('live')
  const switcher = (
    <Segmented
      label="Logs view"
      value={mode}
      onChange={setMode}
      options={[
        { key: 'live', label: 'Live' },
        { key: 'search', label: 'Search history' },
      ]}
    />
  )
  return mode === 'live' ? <LiveLogs pod={pod} switcher={switcher} /> : <SearchLogs pod={pod} switcher={switcher} />
}

/** Follows /logs as a text stream with auto-scroll that pauses when you scroll up. */
function LiveLogs({ pod, switcher }: { pod: Pod; switcher: ReactNode }) {
  const authz = useAuthz()
  const [lines, setLines] = useState<string[]>([])
  const [state, setState] = useState<StreamState>('connecting')
  const [error, setError] = useState('')
  const [tail, setTail] = useState(300)
  const [wrap, setWrap] = useState(true)
  const [stuck, setStuck] = useState(true)
  const [epoch, setEpoch] = useState(0)
  const box = useRef<HTMLDivElement>(null)
  const pending = useRef<string[]>([])
  const partial = useRef('')
  const frame = useRef(0)

  const flush = useCallback(() => {
    frame.current = 0
    const add = pending.current
    pending.current = []
    if (add.length) setLines((l) => (l.length + add.length > MAX_LINES ? [...l, ...add].slice(-MAX_LINES) : [...l, ...add]))
  }, [])

  useEffect(() => {
    const ac = new AbortController()
    setLines([])
    pending.current = []
    partial.current = ''
    setState('connecting')
    setError('')
    ;(async () => {
      try {
        const res = await fetch(`${API_BASE}${podPath(pod.name)}/logs?tail=${tail}&follow=1`, { credentials: 'same-origin', signal: ac.signal })
        if (!res.ok) {
          let msg = res.statusText
          try {
            msg = (await res.json())?.error?.message ?? msg
          } catch {
            /* plain text */
          }
          setError(msg ? msg[0].toUpperCase() + msg.slice(1) : 'Could not read logs.')
          setState('error')
          return
        }
        setState('live')
        const reader = res.body!.getReader()
        const dec = new TextDecoder()
        for (;;) {
          const { value, done } = await reader.read()
          if (done) break
          const text = partial.current + dec.decode(value, { stream: true })
          const parts = text.split('\n')
          partial.current = parts.pop() ?? ''
          pending.current.push(...parts.map((l) => l.replace(/\r$/, '')))
          if (!frame.current) frame.current = requestAnimationFrame(flush)
        }
        if (partial.current) pending.current.push(partial.current)
        partial.current = ''
        flush()
        setState('ended')
      } catch (e) {
        if ((e as Error).name === 'AbortError') return
        setError('The log stream was interrupted.')
        setState('error')
      }
    })()
    return () => {
      ac.abort()
      if (frame.current) cancelAnimationFrame(frame.current)
      frame.current = 0
    }
  }, [pod.name, tail, epoch, flush])

  // Reconnect automatically when the pod (re)starts after the stream ended.
  const phase = pod.status.phase
  const startedAt = pod.status.startedAt
  const prevStart = useRef(startedAt)
  useEffect(() => {
    if (startedAt && startedAt !== prevStart.current && phase === 'running') setEpoch((e) => e + 1)
    prevStart.current = startedAt
  }, [startedAt, phase])

  useLayoutEffect(() => {
    const el = box.current
    if (el && stuck) el.scrollTop = el.scrollHeight
  }, [lines, stuck, wrap])

  const onScroll = () => {
    const el = box.current
    if (!el) return
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24
    if (atBottom !== stuck) setStuck(atBottom)
  }

  return (
    <div className="tool">
      <div className="tool__bar">
        {switcher}
        <span className={cx('stream-state', `stream-state--${state}`)}>
          <span className="phase__dot" aria-hidden />
          {state === 'live' ? 'Live' : state === 'connecting' ? 'Connecting' : state === 'ended' ? 'Stream ended' : 'Not available'}
        </span>
        <div className="grow" />
        <Select size="sm" value={tail} onChange={(e) => setTail(Number(e.target.value))} aria-label="History" style={{ width: 'auto' }}>
          <option value={100}>Last 100 lines</option>
          <option value={300}>Last 300 lines</option>
          <option value={1000}>Last 1,000 lines</option>
          <option value={5000}>Last 5,000 lines</option>
        </Select>
        <Switch checked={wrap} onChange={setWrap} label={<span className="tool__switch">Wrap</span>} />
        <Button size="sm" variant="ghost" iconOnly icon={IconRefresh} aria-label="Reconnect" title="Reconnect" onClick={() => setEpoch((e) => e + 1)} />
        <Button size="sm" variant="ghost" iconOnly icon={IconTrash} aria-label="Clear view" title="Clear view" onClick={() => setLines([])} />
        <Button
          size="sm"
          variant="ghost"
          iconOnly
          icon={IconDownload}
          aria-label="Download log"
          title="Download log"
          onClick={() => downloadText(`${pod.name}-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')}.log`, lines.join('\n').replace(/\x1b\[[0-9;?]*[A-Za-z]/g, ''))}
        />
      </div>
      <div className="tool__body">
        <div ref={box} className={cx('logs', wrap && 'logs--wrap')} onScroll={onScroll} tabIndex={0} role="log" aria-live="off" aria-label={`Logs for ${pod.name}`}>
          {state === 'error' ? (
            <div className="logs__empty">
              <strong>{error}</strong>
              <span>Logs appear once the pod has started on its server.</span>
            </div>
          ) : lines.length === 0 ? (
            <div className="logs__empty">
              <span>{state === 'connecting' ? 'Connecting…' : 'No output yet. New lines appear here as the pod writes them.'}</span>
            </div>
          ) : (
            lines.map((l, i) => <AnsiLine key={i} text={l} />)
          )}
        </div>
        {!stuck && lines.length > 0 && (
          <button
            type="button"
            className="jump"
            onClick={() => {
              setStuck(true)
              const el = box.current
              if (el) el.scrollTop = el.scrollHeight
            }}
          >
            <IconChevronDown size={16} />
            Paused. Jump to latest
          </button>
        )}
      </div>
      {pod.console && authz.can('pods.console', `pod:${pod.name}`) && <ConsoleInput pod={pod} />}
    </div>
  )
}

/** A line typed into the pod's console (its stdin), like a game server console. */
function ConsoleInput({ pod }: { pod: Pod }) {
  const [line, setLine] = useState('')
  const [history, setHistory] = useState<string[]>([])
  const [at, setAt] = useState(-1)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const send = async () => {
    const cmd = line.trim()
    if (!cmd) return
    setBusy(true)
    setError(null)
    try {
      await api(`${podPath(pod.name)}/console`, { method: 'POST', body: { command: cmd }, quiet: true })
      setHistory((h) => [cmd, ...h.filter((x) => x !== cmd)].slice(0, 50))
      setLine('')
      setAt(-1)
    } catch (e) {
      setError(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form
      className="console-input"
      onSubmit={(e) => {
        e.preventDefault()
        send()
      }}
    >
      <span className="console-input__prompt mono" aria-hidden>
        &gt;
      </span>
      <Input
        mono
        value={line}
        disabled={busy}
        aria-label="Console command"
        placeholder={pod.status.phase === 'running' ? 'Type a command, e.g. say Hello' : 'The pod is not running'}
        onChange={(e) => setLine(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'ArrowUp' && history.length) {
            e.preventDefault()
            const n = Math.min(at + 1, history.length - 1)
            setAt(n)
            setLine(history[n])
          } else if (e.key === 'ArrowDown') {
            e.preventDefault()
            const n = at - 1
            setAt(n)
            setLine(n >= 0 ? history[n] : '')
          }
        }}
      />
      <Button type="submit" size="sm" variant="primary" loading={busy} disabled={!line.trim()}>
        Send
      </Button>
      {error && <span className="console-input__error">{error}</span>}
    </form>
  )
}

interface SearchResult {
  matches: { time: string; line: string }[]
  total: number
  truncated: boolean
  retentionDays: number
}

const RANGES = [
  { key: '1h', label: 'Last hour' },
  { key: '24h', label: 'Last 24 hours' },
  { key: '7d', label: 'Last 7 days' },
  { key: '30d', label: 'Last 30 days' },
  { key: '365d', label: 'Everything kept' },
]

/** Searches the stored log history (kept on the pod's server for the retention period). */
function SearchLogs({ pod, switcher }: { pod: Pod; switcher: ReactNode }) {
  const [text, setText] = useState('')
  const [regex, setRegex] = useState(false)
  const [range, setRange] = useState('24h')
  const [wrap, setWrap] = useState(true)
  const [query, setQuery] = useState<{ q: string; regex: boolean; range: string }>({ q: '', regex: false, range: '24h' })
  const q = useQuery({
    queryKey: ['logsearch', pod.name, query],
    queryFn: () =>
      api<SearchResult>(`${podPath(pod.name)}/logs/search`, { query: { q: query.q, regex: query.regex ? '1' : undefined, since: query.range, limit: 1000 } }),
  })
  const run = () => setQuery({ q: text, regex, range })
  const download = `${API_BASE}${podPath(pod.name)}/logs/download?since=${encodeURIComponent(range)}`
  const lc = query.q.toLowerCase()
  const highlight = (line: string) => {
    if (!query.q || query.regex) return line
    const i = line.toLowerCase().indexOf(lc)
    if (i < 0) return line
    return (
      <>
        {line.slice(0, i)}
        <mark>{line.slice(i, i + query.q.length)}</mark>
        {line.slice(i + query.q.length)}
      </>
    )
  }
  return (
    <div className="tool">
      <form
        className="tool__bar"
        onSubmit={(e) => {
          e.preventDefault()
          run()
        }}
      >
        {switcher}
        <Input size="sm" value={text} onChange={(e) => setText(e.target.value)} placeholder={regex ? 'Regular expression' : 'Text to find (empty: everything)'} aria-label="Search" style={{ maxWidth: 280 }} mono={regex} />
        <Switch checked={regex} onChange={setRegex} label={<span className="tool__switch">Regex</span>} />
        <Select size="sm" value={range} onChange={(e) => setRange(e.target.value)} aria-label="Time range" style={{ width: 'auto' }}>
          {RANGES.map((r) => (
            <option key={r.key} value={r.key}>
              {r.label}
            </option>
          ))}
        </Select>
        <Button size="sm" type="submit" icon={IconSearch} loading={q.isFetching}>
          Search
        </Button>
        <div className="grow" />
        <Switch checked={wrap} onChange={setWrap} label={<span className="tool__switch">Wrap</span>} />
        <a className="btn btn--ghost btn--sm btn--icon" href={download} download title="Download this time range" aria-label="Download this time range">
          <IconDownload size={16} />
        </a>
      </form>
      <div className="tool__body">
        <div className={cx('logs', wrap && 'logs--wrap')} tabIndex={0} role="log" aria-label={`Search results for ${pod.name}`}>
          {q.isError ? (
            <div className="logs__empty">
              <strong>{errorMessage(q.error)}</strong>
            </div>
          ) : q.isPending ? (
            <div className="logs__empty">
              <span>Searching…</span>
            </div>
          ) : q.data.matches.length === 0 ? (
            <div className="logs__empty">
              <span>
                {query.q ? 'Nothing matches in this time range.' : 'No stored output in this time range.'} Output is kept for {q.data.retentionDays} days.
              </span>
            </div>
          ) : (
            <>
              <div className="logs__meta">
                {q.data.truncated ? `Newest 1,000 of ${q.data.total.toLocaleString()} matching lines` : `${q.data.total.toLocaleString()} matching line${q.data.total === 1 ? '' : 's'}`}
                , newest first. Kept for {q.data.retentionDays} days.
              </div>
              {q.data.matches.map((m, i) => (
                <div key={i} className="logline">
                  <time className="logline__time" dateTime={m.time} title={new Date(m.time).toLocaleString()}>
                    {new Date(m.time).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' })}
                  </time>
                  <span>{highlight(m.line.replace(/\x1b\[[0-9;?]*[A-Za-z]/g, ''))}</span>
                </div>
              ))}
            </>
          )}
        </div>
      </div>
    </div>
  )
}
