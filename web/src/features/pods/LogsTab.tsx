import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Button, Select, Switch, cx } from '../../components'
import { IconChevronDown, IconDownload, IconRefresh, IconTrash } from '../../icons'
import { API_BASE } from '../../lib/api'
import { downloadText } from '../../lib/format'
import { podPath } from '../../lib/pods'
import type { Pod } from '../../lib/workloads'
import { AnsiLine } from './ansi'

const MAX_LINES = 5000

type StreamState = 'connecting' | 'live' | 'ended' | 'error'

/** Follows /logs as a text stream with auto-scroll that pauses when you scroll up. */
export function LogsTab({ pod }: { pod: Pod }) {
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
    </div>
  )
}
