import { useState } from 'react'
import { Button, PageHeader, Segmented } from '../components'
import { IconAdd } from '../icons'
import { useAuthz } from '../lib/session'
import type { SecretScope } from '../lib/workloads'
import { SCOPE_INFO, SecretsPanel } from '../features/secrets/SecretsPanel'

type Filter = 'all' | SecretScope

export function Secrets() {
  const authz = useAuthz()
  const [filter, setFilter] = useState<Filter>('all')
  const [adding, setAdding] = useState(false)
  return (
    <>
      <PageHeader
        title="Secrets"
        description="Passwords and API keys, encrypted on your servers and handed to pods as environment variables or files."
        actions={
          authz.canAny('secrets.write') && (
            <Button variant="primary" icon={IconAdd} onClick={() => setAdding(true)}>
              Add secret
            </Button>
          )
        }
      />
      <div className="toolbar toolbar--scope">
        <Segmented<Filter>
          label="Scope"
          value={filter}
          onChange={setFilter}
          options={[
            { key: 'all', label: 'All' },
            { key: 'global', label: SCOPE_INFO.global.label },
            { key: 'machine', label: SCOPE_INFO.machine.label },
            { key: 'pod', label: SCOPE_INFO.pod.label },
          ]}
        />
        <span className="muted toolbar__note">
          {filter === 'all' ? 'Global secrets reach every server; server and pod secrets stay on one server.' : SCOPE_INFO[filter].description}
        </span>
      </div>
      <SecretsPanel scope={filter === 'all' ? undefined : filter} adding={adding} onAdding={setAdding} />
    </>
  )
}
