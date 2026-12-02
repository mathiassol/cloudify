const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })
const dtf = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
const df = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' })

function toDate(v?: string | null): Date | null {
  if (!v) return null
  const d = new Date(v)
  // Go zero time marshals as 0001-01-01; treat as "never".
  if (Number.isNaN(d.getTime()) || d.getUTCFullYear() < 1971) return null
  return d
}

export function formatDateTime(v?: string | null, fallback = 'Never'): string {
  const d = toDate(v)
  return d ? dtf.format(d) : fallback
}

export function formatDate(v?: string | null, fallback = 'Never'): string {
  const d = toDate(v)
  return d ? df.format(d) : fallback
}

const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ['year', 31536000],
  ['month', 2592000],
  ['week', 604800],
  ['day', 86400],
  ['hour', 3600],
  ['minute', 60],
]

export function relativeTime(v?: string | null, fallback = 'Never'): string {
  const d = toDate(v)
  if (!d) return fallback
  const diff = (d.getTime() - Date.now()) / 1000
  const abs = Math.abs(diff)
  if (abs < 45) return diff < 0 ? 'Just now' : 'In a moment'
  for (const [unit, secs] of UNITS) {
    if (abs >= secs || unit === 'minute') return capital(rtf.format(Math.round(diff / secs), unit))
  }
  return dtf.format(d)
}

export function isPast(v?: string | null): boolean {
  const d = toDate(v)
  return !!d && d.getTime() < Date.now()
}

function capital(s: string) {
  return s.charAt(0).toUpperCase() + s.slice(1)
}

/** Short, friendly description of a user agent string. */
export function describeUserAgent(ua?: string): string {
  if (!ua) return 'Unknown device'
  if (/cloudify/i.test(ua)) return 'Cloudify CLI'
  const browser = /Edg\//.test(ua)
    ? 'Edge'
    : /OPR\//.test(ua)
      ? 'Opera'
      : /Firefox\//.test(ua)
        ? 'Firefox'
        : /Chrome\//.test(ua)
          ? 'Chrome'
          : /Safari\//.test(ua)
            ? 'Safari'
            : /curl/i.test(ua)
              ? 'curl'
              : 'Browser'
  const os = /Windows/.test(ua)
    ? 'Windows'
    : /iPhone|iPad/.test(ua)
      ? 'iOS'
      : /Mac OS X/.test(ua)
        ? 'macOS'
        : /Android/.test(ua)
          ? 'Android'
          : /Linux/.test(ua)
            ? 'Linux'
            : ''
  return os ? `${browser} on ${os}` : browser
}

export function isMobileUA(ua?: string): boolean {
  return !!ua && /iPhone|iPad|Android|Mobile/.test(ua)
}

/** Suggested passkey name for the current device. */
export function suggestedPasskeyName(): string {
  const ua = navigator.userAgent
  if (/Windows/.test(ua)) return 'Windows Hello'
  if (/iPhone/.test(ua)) return 'iPhone'
  if (/iPad/.test(ua)) return 'iPad'
  if (/Mac OS X/.test(ua)) return 'Mac'
  if (/Android/.test(ua)) return 'Android phone'
  return describeUserAgent(ua)
}

export function initials(name: string): string {
  const parts = name.trim().split(/[\s._-]+/).filter(Boolean)
  if (parts.length === 0) return '?'
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase()
  return (parts[0][0] + parts[1][0]).toUpperCase()
}

export function pluralise(n: number, one: string, many = one + 's'): string {
  return `${n} ${n === 1 ? one : many}`
}

export const USERNAME_RE = /^[a-z0-9][a-z0-9._-]{1,31}$/

/** Inline validation message for a username, or null when valid. */
export function usernameError(v: string): string | null {
  if (!v) return 'Choose a username.'
  if (v.length < 2) return 'Use at least 2 characters.'
  if (v.length > 32) return 'Use at most 32 characters.'
  if (!/^[a-z0-9]/.test(v)) return 'Start with a lowercase letter or digit.'
  if (!USERNAME_RE.test(v)) return "Use lowercase letters, digits, '.', '_' or '-'."
  return null
}

export function passwordError(v: string): string | null {
  if (v.length < 10) return 'Use at least 10 characters.'
  if (v.length > 256) return 'Use at most 256 characters.'
  return null
}

export function downloadText(filename: string, text: string) {
  const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    // Fallback for non-secure contexts (plain-HTTP LAN access).
    try {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.setAttribute('readonly', '')
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.select()
      const ok = document.execCommand('copy')
      ta.remove()
      return ok
    } catch {
      return false
    }
  }
}
