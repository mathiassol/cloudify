import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Field, Input, Panel, PasswordInput, SkeletonText, useToast } from '../components'
import { IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { isMissingRoute, wk } from '../lib/pods'

interface ClusterInfo {
  name?: string
  consoleHost?: string
  zone?: string
  cloudflare: boolean
  tunnel?: { id?: string; local?: { running?: boolean; lastError?: string } }
  requiredScopes?: string[]
}

/** Cloudflare connection for endpoints and the console address (GET/PUT /cluster). */
export function CloudflarePanel() {
  const qc = useQueryClient()
  const toast = useToast()
  const q = useQuery({
    queryKey: ['cluster'],
    queryFn: async () => {
      try {
        return await api<ClusterInfo>('/cluster')
      } catch (e) {
        if (!isMissingRoute(e)) throw e
      }
      // GET /cluster can be shadowed by the cluster module's /cluster/* routes;
      // an empty PUT changes nothing and returns the same document.
      try {
        return await api<ClusterInfo>('/cluster/cloudflare', { method: 'PUT', body: {} })
      } catch (e) {
        if (isMissingRoute(e)) return null
        throw e
      }
    },
  })
  const [token, setToken] = useState('')
  const [host, setHost] = useState<string | null>(null)
  const save = useMutation({
    mutationFn: (body: { token?: string; consoleHost?: string }) => api<ClusterInfo>('/cluster/cloudflare', { method: 'PUT', body }),
    onSuccess: (r) => {
      qc.setQueryData(['cluster'], r)
      qc.invalidateQueries({ queryKey: ['endpoints'] })
      qc.invalidateQueries({ queryKey: wk.zones })
      setToken('')
      setHost(null)
      toast.success('Cloudflare settings saved')
    },
    onError: (e) => toast.error(e, 'Could not save Cloudflare settings'),
  })

  if (q.data === null) return null
  const info = q.data
  const consoleHost = host ?? info?.consoleHost ?? ''
  const tunnel = info?.tunnel?.local

  return (
    <Panel
      title="Cloudflare"
      description="Publishes pods on your domain and gives the console a public HTTPS address through a Cloudflare tunnel."
      actions={info && (info.cloudflare ? <Badge tone="success">Connected</Badge> : <Badge>Not connected</Badge>)}
      footer={
        <Button
          variant="primary"
          loading={save.isPending}
          disabled={!token && consoleHost === (info?.consoleHost ?? '')}
          onClick={() => save.mutate({ ...(token ? { token: token.trim() } : {}), ...(consoleHost !== (info?.consoleHost ?? '') ? { consoleHost: consoleHost.trim() } : {}) })}
        >
          Save changes
        </Button>
      }
    >
      {q.isPending ? (
        <SkeletonText lines={3} />
      ) : q.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(q.error)}
        </Callout>
      ) : (
        <div className="stack">
          <Field
            label={info?.cloudflare ? 'Replace API token' : 'API token'}
            optional={info?.cloudflare}
            hint={
              info?.requiredScopes?.length ? (
                <>
                  Create a token at dash.cloudflare.com with these permissions:
                  <ul className="scope-list">
                    {info.requiredScopes.map((x) => (
                      <li key={x}>{x}</li>
                    ))}
                  </ul>
                </>
              ) : (
                'Create an API token in the Cloudflare dashboard with DNS and Tunnel edit access.'
              )
            }
          >
            <PasswordInput mono autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} placeholder={info?.cloudflare ? 'Leave empty to keep the current token' : undefined} />
          </Field>
          <Field label="Console address" optional hint="Where this console is reachable, e.g. cloud.example.dev. Creates the tunnel and DNS record.">
            <Input mono autoComplete="off" spellCheck={false} value={consoleHost} onChange={(e) => setHost(e.target.value)} placeholder="cloud.example.dev" />
          </Field>
          {info?.cloudflare && info.tunnel?.id && (
            <div className="muted" style={{ fontSize: 13 }}>
              Tunnel {tunnel?.running ? 'running on this server' : 'not running on this server'}
              {tunnel?.lastError ? `: ${tunnel.lastError}` : '.'}
            </div>
          )}
        </div>
      )}
    </Panel>
  )
}
