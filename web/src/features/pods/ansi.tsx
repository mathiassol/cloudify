import { memo, type CSSProperties } from 'react'

// Minimal ANSI SGR renderer for log lines: 16/256/truecolour foreground and
// background, bold, dim, italic, underline. Other escape sequences are dropped.

interface Style {
  fg?: string
  bg?: string
  bold?: boolean
  dim?: boolean
  italic?: boolean
  underline?: boolean
}

const BASE = ['black', 'red', 'green', 'yellow', 'blue', 'magenta', 'cyan', 'white']

function c256(n: number): string {
  if (n < 8) return `var(--ansi-${BASE[n]})`
  if (n < 16) return `var(--ansi-bright-${BASE[n - 8]})`
  if (n < 232) {
    const i = n - 16
    const v = (x: number) => (x === 0 ? 0 : 55 + x * 40)
    return `rgb(${v(Math.floor(i / 36))} ${v(Math.floor(i / 6) % 6)} ${v(i % 6)})`
  }
  const g = 8 + (n - 232) * 10
  return `rgb(${g} ${g} ${g})`
}

function applySGR(st: Style, params: number[]): Style {
  const s = { ...st }
  if (params.length === 0) params = [0]
  for (let i = 0; i < params.length; i++) {
    const p = params[i]
    if (p === 0) {
      for (const k of Object.keys(s)) delete s[k as keyof Style]
    } else if (p === 1) s.bold = true
    else if (p === 2) s.dim = true
    else if (p === 3) s.italic = true
    else if (p === 4) s.underline = true
    else if (p === 22) s.bold = s.dim = false
    else if (p === 23) s.italic = false
    else if (p === 24) s.underline = false
    else if (p >= 30 && p <= 37) s.fg = `var(--ansi-${BASE[p - 30]})`
    else if (p >= 90 && p <= 97) s.fg = `var(--ansi-bright-${BASE[p - 90]})`
    else if (p === 39) s.fg = undefined
    else if (p >= 40 && p <= 47) s.bg = `var(--ansi-${BASE[p - 40]})`
    else if (p >= 100 && p <= 107) s.bg = `var(--ansi-bright-${BASE[p - 100]})`
    else if (p === 49) s.bg = undefined
    else if (p === 38 || p === 48) {
      let col: string | undefined
      if (params[i + 1] === 5) {
        col = c256(params[i + 2] ?? 0)
        i += 2
      } else if (params[i + 1] === 2) {
        col = `rgb(${params[i + 2] ?? 0} ${params[i + 3] ?? 0} ${params[i + 4] ?? 0})`
        i += 4
      }
      if (p === 38) s.fg = col
      else s.bg = col
    }
  }
  return s
}

function css(s: Style): CSSProperties | undefined {
  if (!s.fg && !s.bg && !s.bold && !s.dim && !s.italic && !s.underline) return undefined
  return {
    color: s.fg,
    background: s.bg,
    fontWeight: s.bold ? 650 : undefined,
    opacity: s.dim ? 0.7 : undefined,
    fontStyle: s.italic ? 'italic' : undefined,
    textDecoration: s.underline ? 'underline' : undefined,
  }
}

// eslint-disable-next-line no-control-regex
const ESC = /\x1b\[([0-9;?]*)([A-Za-z])|\x1b\][^\x07]*(\x07|\x1b\\)|\x1b[()][A-Z0-9]|[\x00-\x08\x0b-\x1f]/g

export const AnsiLine = memo(function AnsiLine({ text }: { text: string }) {
  if (!text.includes('\x1b') && !/[\x00-\x08\x0b-\x1f]/.test(text)) return <div className="logs__line">{text || ' '}</div>
  const out: { t: string; s?: CSSProperties }[] = []
  let st: Style = {}
  let last = 0
  ESC.lastIndex = 0
  for (let m = ESC.exec(text); m; m = ESC.exec(text)) {
    if (m.index > last) out.push({ t: text.slice(last, m.index), s: css(st) })
    if (m[2] === 'm') st = applySGR(st, m[1] ? m[1].split(';').map((x) => Number(x) || 0) : [])
    last = ESC.lastIndex
  }
  if (last < text.length) out.push({ t: text.slice(last), s: css(st) })
  return (
    <div className="logs__line">
      {out.length === 0
        ? ' '
        : out.map((p, i) =>
            p.s ? (
              <span key={i} style={p.s}>
                {p.t}
              </span>
            ) : (
              p.t
            ),
          )}
    </div>
  )
})
