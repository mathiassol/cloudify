import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Dialog, Disclosure, Field, Input, PasswordInput, Switch, Textarea, useToast } from '../../components'
import { IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import type { Endpoint } from '../../lib/workloads'

/** Badges for an endpoint's protections and routing. */
export function EndpointBadges({ e }: { e: Endpoint }) {
  return (
    <>
      {e.mode === 'direct' && <Badge>direct HTTPS</Badge>}
      {e.auth && <Badge tone="accent">password</Badge>}
      {!!e.allowIps?.length && <Badge tone="accent">allowlist</Badge>}
      {!!e.accessEmails?.length && <Badge tone="accent">Cloudflare Access</Badge>}
      {e.httpsOnly && <Badge>HTTPS only</Badge>}
    </>
  )
}

const lines = (s: string) =>
  s
    .split(/[\n,]+/)
    .map((x) => x.trim())
    .filter(Boolean)

/** Endpoint → Options: path, redirect, headers, password, allowlist, Access. */
export function EndpointOptionsDialog({ e, onClose }: { e: Endpoint; onClose: () => void }) {
  const qc = useQueryClient()
  const toast = useToast()
  const http = e.kind === 'http'
  const [path, setPath] = useState(e.path ?? '')
  const [strip, setStrip] = useState(!!e.stripPath)
  const [redirect, setRedirect] = useState(e.redirect ?? '')
  const [httpsOnly, setHttpsOnly] = useState(!!e.httpsOnly)
  const [headers, setHeaders] = useState(
    Object.entries(e.headers ?? {})
      .map(([k, v]) => `${k}: ${v}`)
      .join('\n'),
  )
  const [user, setUser] = useState(e.auth?.user ?? '')
  const [password, setPassword] = useState('')
  const [allow, setAllow] = useState((e.allowIps ?? []).join('\n'))
  const [access, setAccess] = useState((e.accessEmails ?? []).join('\n'))
  const save = useMutation({
    mutationFn: () => {
      const body: Record<string, unknown> = { allowIps: lines(allow) }
      if (http) {
        const h: Record<string, string> = {}
        for (const l of headers.split('\n')) {
          const i = l.indexOf(':')
          if (i > 0) h[l.slice(0, i).trim()] = l.slice(i + 1).trim()
        }
        Object.assign(body, { path, stripPath: strip, redirect, httpsOnly, headers: h, accessEmails: lines(access) })
        if (!user.trim()) Object.assign(body, { authUser: '', authPassword: '' })
        else if (password) Object.assign(body, { authUser: user.trim(), authPassword: password })
        else if (e.auth && user.trim() !== e.auth.user) body.authUser = user.trim()
      }
      return api<{ endpoint: Endpoint }>(`/endpoints/${encodeURIComponent(e.id)}`, { method: 'PATCH', body })
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['endpoints'] })
      toast.success('Endpoint updated', e.host + (e.path ?? ''))
      onClose()
    },
  })
  const needsPassword = !!user.trim() && !e.auth && !password
  return (
    <Dialog
      open
      wide
      onClose={() => !save.isPending && onClose()}
      title={`Options for ${e.host}${e.path ?? ''}`}
      description={http ? 'How requests are routed and who may get through.' : 'Who may connect.'}
      onSubmit={() => !needsPassword && save.mutate()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={needsPassword}>
            Save options
          </Button>
        </>
      }
    >
      <div className="stack">
        {save.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(save.error)}
          </Callout>
        )}
        {http && (
          <>
            <div className="form-grid">
              <Field label="Path" optional hint="Serve only this path; other endpoints can share the hostname.">
                <Input mono value={path} onChange={(ev) => setPath(ev.target.value)} placeholder="/ (everything)" />
              </Field>
              <Field label="Redirect to" optional hint="Send visitors elsewhere instead of to the pod, keeping the path.">
                <Input mono value={redirect} onChange={(ev) => setRedirect(ev.target.value)} placeholder="https://example.dev" />
              </Field>
            </div>
            {path && path !== '/' && (
              <Switch checked={strip} onChange={setStrip} label="Remove the path before passing the request on" description={`${path}/orders reaches the pod as /orders.`} />
            )}
            <Switch checked={httpsOnly} onChange={setHttpsOnly} label="HTTPS only" description="Plain HTTP requests are redirected to HTTPS." />
            <Field label="Response headers" optional hint="One per line, Name: value. A name with no value removes that header.">
              <Textarea className="mono" rows={3} value={headers} onChange={(ev) => setHeaders(ev.target.value)} placeholder="Strict-Transport-Security: max-age=31536000" />
            </Field>
            <div className="form-grid">
              <Field label="User name" optional hint="Visitors must sign in (the browser asks). Empty turns it off.">
                <Input value={user} onChange={(ev) => setUser(ev.target.value)} autoComplete="off" />
              </Field>
              <Field
                label="Password"
                optional={!!e.auth || !user.trim()}
                hint={e.auth ? 'Leave empty to keep the current password.' : 'At least 8 characters.'}
                error={needsPassword ? 'Set a password for this user.' : undefined}
              >
                <PasswordInput value={password} onChange={(ev) => setPassword(ev.target.value)} autoComplete="new-password" />
              </Field>
            </div>
          </>
        )}
        <Field label="Allowed addresses" optional hint="One IP address or network per line (203.0.113.0/24). Empty lets everyone in.">
          <Textarea className="mono" rows={2} value={allow} onChange={(ev) => setAllow(ev.target.value)} />
        </Field>
        {http && e.mode !== 'direct' && (
          <Disclosure summary="Cloudflare Access" hint="Sign-in by email, handled by Cloudflare">
            <Field
              label="Allowed people"
              optional
              hint="Email addresses or @domains, one per line. Visitors get a one-time code by email. Needs the Cloudflare token permission Access: Apps and Policies → Edit."
            >
              <Textarea className="mono" rows={3} value={access} onChange={(ev) => setAccess(ev.target.value)} placeholder={'ann@example.com\n@example.com'} />
            </Field>
          </Disclosure>
        )}
      </div>
    </Dialog>
  )
}
