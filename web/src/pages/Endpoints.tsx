import { useState } from 'react'
import { Button, PageHeader } from '../components'
import { IconAdd } from '../icons'
import { useEndpoints } from '../lib/pods'
import { useAuthz } from '../lib/session'
import { EndpointsPanel } from '../features/endpoints/EndpointsPanel'

export function Endpoints() {
  const authz = useAuthz()
  const q = useEndpoints()
  const [adding, setAdding] = useState(false)
  const canManage = authz.canAny('endpoints.manage')
  return (
    <>
      <PageHeader
        title="Endpoints"
        description="Public addresses on your domain that route to pods: websites through the Cloudflare tunnel, game servers and other TCP/UDP services on their own port."
        actions={
          canManage &&
          !q.data?.unavailable &&
          (q.data?.endpoints.length ?? 0) > 0 && (
            <Button variant="primary" icon={IconAdd} onClick={() => setAdding(true)}>
              Add endpoint
            </Button>
          )
        }
      />
      <EndpointsPanel adding={adding} onAdding={setAdding} />
    </>
  )
}
