import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Field, Input, Panel, SkeletonText, Switch, useToast } from '../components'
import { IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'

interface DirectView {
  direct: { enabled: boolean; email?: string; directory?: string; servers?: string[] }
  servers: { id: string; name: string; publicIp?: string; publicIpv6?: string; publicDirect?: boolean; answers: boolean }[]
  here: { listening: boolean; error?: string }
}

/** Settings → HTTPS without Cloudflare. */
export function DirectHttpsPanel() {
  const qc = useQueryClient()
  const toast = useToast()
  const q = useQuery({ queryKey: ['edge', 'direct'], queryFn: () => api<DirectView>('/edge/direct'), refetchInterval: 20_000 })
  const [enabled, setEnabled] = useState(false)
  const [email, setEmail] = useState('')
  useEffect(() => {
    if (!q.data) return
    setEnabled(q.data.direct.enabled)
    setEmail(q.data.direct.email ?? '')
  }, [q.data])
  const save = useMutation({
    mutationFn: () => api('/edge/direct', { method: 'PUT', body: { ...q.data?.direct, enabled, email: email.trim() } }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['edge', 'direct'] })
      toast.success(enabled ? 'HTTPS without Cloudflare is on' : 'HTTPS without Cloudflare is off')
    },
    onError: (e) => toast.error(e, 'Could not save'),
  })
  const dirty = q.data && (enabled !== q.data.direct.enabled || email.trim() !== (q.data.direct.email ?? ''))
  return (
    <Panel
      title="HTTPS without Cloudflare"
      description="Servers with their own public IP answer on ports 80 and 443 and get free certificates from Let's Encrypt. Use it for domains outside Cloudflare, or when you prefer not to route traffic through Cloudflare."
    >
      {q.isPending ? (
        <SkeletonText lines={2} />
      ) : q.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(q.error)}
        </Callout>
      ) : (
        <div className="stack">
          <Switch
            checked={enabled}
            onChange={setEnabled}
            label="Serve HTTPS directly"
            description="Endpoints on domains outside Cloudflare use it automatically. Ports 80 and 443 must be free and open in your provider's firewall."
          />
          {enabled && (
            <Field label="Email for certificate notices" optional hint="Let's Encrypt writes here if a certificate is about to expire unnoticed.">
              <Input type="email" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="you@example.com" />
            </Field>
          )}
          <ul className="stack" style={{ ['--gap' as string]: '6px', fontSize: 13, listStyle: 'none', padding: 0 }}>
            {q.data.servers.map((s) => (
              <li key={s.id} className="row" style={{ ['--gap' as string]: '8px' }}>
                <strong>{s.name}</strong>
                <span className="mono muted">
                  {[s.publicIp, s.publicIpv6].filter(Boolean).join(', ') || 'no public IP'}
                </span>
                {s.answers ? <Badge tone="success">answers</Badge> : <Badge>{s.publicDirect ? 'off' : 'behind a router'}</Badge>}
              </li>
            ))}
          </ul>
          {q.data.here.error && (
            <Callout tone="warning" icon={IconWarning} title="This server cannot answer">
              {q.data.here.error}
            </Callout>
          )}
          {dirty && (
            <div>
              <Button variant="primary" size="sm" loading={save.isPending} onClick={() => save.mutate()}>
                Save
              </Button>
            </div>
          )}
        </div>
      )}
    </Panel>
  )
}
