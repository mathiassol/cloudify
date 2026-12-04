// Thin fetch wrapper for the Cloudify API (/api/v1).
// - Cookie session (HttpOnly cfy_session), same-origin credentials.
// - Every mutating request carries the CSRF header X-Cloudify: 1.
// - Errors are {error:{code,message}} and surface as ApiError.

export const API_BASE = '/api/v1'

export class ApiError extends Error {
  status: number
  code: string
  /** Optional structured context from the server (error.details). */
  details?: unknown
  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
  }
}

type Method = 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'

export interface RequestOptions {
  method?: Method
  /** Object bodies are JSON encoded; strings are sent verbatim (already JSON). */
  body?: unknown
  query?: Record<string, string | number | undefined>
  signal?: AbortSignal
  /** Skip the global 401/enrolment handlers (used by the login flow itself). */
  quiet?: boolean
}

type GlobalHandler = (err: ApiError) => void
const handlers = new Set<GlobalHandler>()

/** Subscribe to auth-relevant API errors (unauthorized, enroll_2fa_required). */
export function onAuthError(fn: GlobalHandler): () => void {
  handlers.add(fn)
  return () => handlers.delete(fn)
}

export async function api<T = unknown>(path: string, opts: RequestOptions = {}): Promise<T> {
  const method = opts.method ?? (opts.body === undefined ? 'GET' : 'POST')
  let url = API_BASE + path
  if (opts.query) {
    const qs = new URLSearchParams()
    for (const [k, v] of Object.entries(opts.query)) if (v !== undefined) qs.set(k, String(v))
    const s = qs.toString()
    if (s) url += (url.includes('?') ? '&' : '?') + s
  }
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (method !== 'GET') headers['X-Cloudify'] = '1'
  let body: BodyInit | undefined
  if (opts.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body)
  } else if (method !== 'GET') {
    // The API decodes JSON bodies strictly; send an empty object for bodiless POSTs.
    headers['Content-Type'] = 'application/json'
    body = method === 'DELETE' ? undefined : '{}'
  }

  let res: Response
  try {
    res = await fetch(url, { method, headers, body, credentials: 'same-origin', signal: opts.signal })
  } catch (e) {
    if ((e as Error).name === 'AbortError') throw e
    throw new ApiError(0, 'network', 'Cannot reach the Cloudify server. Check your connection.')
  }

  const text = await res.text()
  let data: unknown = undefined
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = undefined
    }
  }

  if (!res.ok) {
    const e = (data as { error?: { code?: string; message?: string; details?: unknown } } | undefined)?.error
    const err = new ApiError(res.status, e?.code ?? `http_${res.status}`, e?.message ?? res.statusText ?? 'Request failed', e?.details)
    if (!opts.quiet && (err.code === 'unauthorized' || err.code === 'enroll_2fa_required')) {
      handlers.forEach((h) => h(err))
    }
    throw err
  }
  return data as T
}

/** Human message for any thrown value. */
export function errorMessage(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === 'too_many_attempts') return 'Too many failed attempts. Wait a few minutes and try again.'
    return capitalise(e.message)
  }
  if (e instanceof Error) return e.message
  return 'Something went wrong.'
}

function capitalise(s: string): string {
  return s ? s[0].toUpperCase() + s.slice(1) : s
}

/** POSTs JSON and saves the binary response as a file download. */
export async function downloadPost(path: string, body: unknown, fallbackName: string): Promise<void> {
  let res: Response
  try {
    res = await fetch(API_BASE + path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Cloudify': '1' },
      body: JSON.stringify(body),
      credentials: 'same-origin',
    })
  } catch {
    throw new ApiError(0, 'network', 'Cannot reach the Cloudify server. Check your connection.')
  }
  if (!res.ok) {
    let e: { code?: string; message?: string } | undefined
    try {
      e = ((await res.json()) as { error?: { code?: string; message?: string } }).error
    } catch {
      e = undefined
    }
    throw new ApiError(res.status, e?.code ?? `http_${res.status}`, e?.message ?? res.statusText ?? 'Request failed')
  }
  const name = /filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') ?? '')?.[1] ?? fallbackName
  const url = URL.createObjectURL(await res.blob())
  const a = document.createElement('a')
  a.href = url
  a.download = name
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 10_000)
}
