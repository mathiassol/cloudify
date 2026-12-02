import { EmptyState, PageHeader, Panel } from '../components'
import type { IconComponent } from '../icons'

/** Placeholder for pages whose module is still being built. */
export function ComingNext({ icon, title, description, detail }: { icon: IconComponent; title: string; description: string; detail: string }) {
  return (
    <>
      <PageHeader title={title} description={description} />
      <Panel>
        <EmptyState icon={icon} title="Coming next" description={detail} />
      </Panel>
    </>
  )
}
