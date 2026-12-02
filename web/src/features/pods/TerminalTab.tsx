import { useCallback, useEffect, useRef, useState } from 'react'
import { Terminal, type ITheme } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import '@xterm/xterm/css/xterm.css'
import { Button, cx } from '../../components'
import { IconRefresh } from '../../icons'
import { API_BASE } from '../../lib/api'
import { podPath } from '../../lib/pods'
import { useResolvedTheme } from '../../lib/theme'
import type { Pod } from '../../lib/workloads'
import { ExecBox } from './ExecBox'

// Terminal palettes tuned to the console tokens: the terminal sits on the
// inset surface, never pure black or white.
const LIGHT: ITheme = {
  background: '#efeff1',
  foreground: '#1b1b20',
  cursor: '#5457d6',
  cursorAccent: '#efeff1',
  selectionBackground: 'rgba(84, 87, 214, 0.22)',
  black: '#1b1b20',
  red: '#c23b32',
  green: '#23845a',
  yellow: '#a8700f',
  blue: '#4a4dc8',
  magenta: '#9b45b5',
  cyan: '#1f7f8f',
  white: '#6b6b75',
  brightBlack: '#92929c',
  brightRed: '#d1453b',
  brightGreen: '#2f9e6b',
  brightYellow: '#c98a1a',
  brightBlue: '#5457d6',
  brightMagenta: '#b25ccc',
  brightCyan: '#2b97a8',
  brightWhite: '#3a3a42',
}

const DARK: ITheme = {
  background: '#27272c',
  foreground: '#e7e7eb',
  cursor: '#8487f0',
  cursorAccent: '#27272c',
  selectionBackground: 'rgba(132, 135, 240, 0.3)',
  black: '#2e2e34',
  red: '#e0645a',
  green: '#4cb787',
  yellow: '#d9a03c',
  blue: '#8487f0',
  magenta: '#c084e0',
  cyan: '#5cc0cf',
  white: '#c9c9d1',
  brightBlack: '#74747e',
  brightRed: '#ec8077',
  brightGreen: '#6fcda2',
  brightYellow: '#e8b960',
  brightBlue: '#a2a5f6',
  brightMagenta: '#d3a2ec',
  brightCyan: '#82d4e0',
  brightWhite: '#f7f7f8',
}

type ConnState = 'connecting' | 'open' | 'exited' | 'error' | 'closed'

const enc = new TextEncoder()

/** Interactive shell over the pod terminal WebSocket (xterm.js). */
export default function TerminalTab({ pod, visible }: { pod: Pod; visible: boolean }) {
  const host = useRef<HTMLDivElement>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const [state, setState] = useState<ConnState>('connecting')
  const [detail, setDetail] = useState('')
  const [session, setSession] = useState(0)
  const theme = useResolvedTheme()
  const running = pod.status.phase === 'running'

  // Create the terminal once.
  useEffect(() => {
    if (!host.current) return
    const small = window.matchMedia('(max-width: 720px)').matches
    const term = new Terminal({
      fontFamily: "'JetBrains Mono Variable', ui-monospace, 'Cascadia Mono', Menlo, monospace",
      fontSize: small ? 12 : 13,
      lineHeight: 1.25,
      cursorBlink: true,
      scrollback: 5000,
      allowProposedApi: false,
      theme: document.documentElement.getAttribute('data-theme') === 'dark' ? DARK : LIGHT,
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.loadAddon(new WebLinksAddon())
    termRef.current = term
    fitRef.current = fit
    let disposed = false
    // Measure glyphs with the real font, not the fallback.
    document.fonts
      .load(`13px 'JetBrains Mono Variable'`)
      .catch(() => undefined)
      .finally(() => {
        if (disposed || !host.current) return
        term.open(host.current)
        try {
          fit.fit()
        } catch {
          /* hidden */
        }
      })
    const ro = new ResizeObserver(() => {
      try {
        if (host.current?.offsetParent) fit.fit()
      } catch {
        /* not yet open */
      }
    })
    ro.observe(host.current)
    return () => {
      disposed = true
      ro.disconnect()
      term.dispose()
      termRef.current = null
    }
  }, [])

  useEffect(() => {
    if (termRef.current) termRef.current.options.theme = theme === 'dark' ? DARK : LIGHT
  }, [theme])

  // Re-fit and focus when the tab becomes visible.
  useEffect(() => {
    if (!visible) return
    requestAnimationFrame(() => {
      try {
        fitRef.current?.fit()
      } catch {
        /* not open */
      }
      termRef.current?.focus()
    })
  }, [visible])

  const connect = useCallback(() => {
    const term = termRef.current
    if (!term) return () => {}
    setState('connecting')
    setDetail('')
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
    const cols = term.cols || 120
    const rows = term.rows || 32
    const ws = new WebSocket(`${proto}//${location.host}${API_BASE}${podPath(pod.name)}/terminal?cols=${cols}&rows=${rows}`)
    ws.binaryType = 'arraybuffer'
    wsRef.current = ws
    let ended = false
    ws.onopen = () => {
      setState('open')
      ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
      term.focus()
    }
    ws.onmessage = (ev) => {
      if (typeof ev.data === 'string') {
        try {
          const c = JSON.parse(ev.data) as { type: string; code?: number; message?: string }
          if (c.type === 'exit') {
            ended = true
            setState('exited')
            setDetail(c.code ? `Shell exited with code ${c.code}.` : 'Shell exited.')
          } else if (c.type === 'error') {
            ended = true
            setState('error')
            setDetail(c.message ? c.message[0].toUpperCase() + c.message.slice(1) + '.' : 'The terminal could not start.')
          }
        } catch {
          /* ignore malformed control frames */
        }
        return
      }
      term.write(new Uint8Array(ev.data as ArrayBuffer))
    }
    ws.onclose = () => {
      if (!ended) {
        setState((s) => (s === 'connecting' ? 'error' : 'closed'))
        setDetail((d) => d || 'The connection closed.')
      }
    }
    const d1 = term.onData((data) => ws.readyState === WebSocket.OPEN && ws.send(enc.encode(data)))
    const d2 = term.onBinary((data) => {
      if (ws.readyState !== WebSocket.OPEN) return
      const buf = new Uint8Array(data.length)
      for (let i = 0; i < data.length; i++) buf[i] = data.charCodeAt(i) & 0xff
      ws.send(buf)
    })
    const d3 = term.onResize(({ cols, rows }) => ws.readyState === WebSocket.OPEN && ws.send(JSON.stringify({ type: 'resize', cols, rows })))
    return () => {
      d1.dispose()
      d2.dispose()
      d3.dispose()
      ended = true
      ws.close()
    }
  }, [pod.name])

  useEffect(() => {
    if (!running) {
      setState('closed')
      setDetail('')
      return
    }
    // Wait a frame so the terminal has opened and measured itself.
    let cleanup = () => {}
    const t = setTimeout(() => {
      termRef.current?.reset()
      cleanup = connect()
    }, 60)
    return () => {
      clearTimeout(t)
      cleanup()
    }
  }, [connect, session, running])

  const send = (s: string) => {
    const ws = wsRef.current
    if (ws?.readyState === WebSocket.OPEN) ws.send(enc.encode(s))
    termRef.current?.focus()
  }

  const showOverlay = state !== 'open' && state !== 'connecting'

  return (
    <div className="stack" style={{ ['--gap' as string]: '12px' }}>
      <div className="tool">
        <div className="tool__bar">
          <span className={cx('stream-state', `stream-state--${state === 'open' ? 'live' : state === 'connecting' ? 'connecting' : 'ended'}`)}>
            <span className="phase__dot" aria-hidden />
            {state === 'open' ? 'Connected' : state === 'connecting' ? 'Connecting' : running ? 'Disconnected' : 'Pod not running'}
          </span>
          <div className="grow" />
          <div className="term-keys" aria-label="Special keys">
            <button type="button" onClick={() => send('\x1b')}>Esc</button>
            <button type="button" onClick={() => send('\t')}>Tab</button>
            <button type="button" onClick={() => send('\x03')} title="Interrupt (Ctrl+C)">Ctrl+C</button>
            <button type="button" onClick={() => send('\x1b[A')} aria-label="Up arrow">↑</button>
            <button type="button" onClick={() => send('\x1b[B')} aria-label="Down arrow">↓</button>
          </div>
          <Button size="sm" variant="ghost" icon={IconRefresh} onClick={() => setSession((s) => s + 1)} disabled={!running}>
            New session
          </Button>
        </div>
        <div className="tool__body term-wrap">
          <div ref={host} className="term" />
          {showOverlay && (
            <div className="term-overlay">
              <div className="term-overlay__card">
                <strong>{!running ? 'The pod isn’t running' : state === 'exited' ? 'Session ended' : 'Not connected'}</strong>
                <span>{!running ? 'Start it to open a shell inside.' : detail}</span>
                {running && (
                  <Button size="sm" variant="primary" icon={IconRefresh} onClick={() => setSession((s) => s + 1)}>
                    Reconnect
                  </Button>
                )}
              </div>
            </div>
          )}
        </div>
      </div>
      <ExecBox pod={pod} />
    </div>
  )
}
