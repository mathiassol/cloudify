import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Callout, Dialog, Switch, Textarea } from '../components'
import { IconUpload, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { pk } from '../lib/projects'

interface Plan {
  changes: { action: 'create' | 'update' | 'delete'; kind: string; name: string; detail?: string }[]
  warnings: string[]
  dryRun: boolean
}

const TONE = { create: 'success', update: 'accent', delete: 'danger' } as const

/** Projects → Apply a project file: config as code from the console. */
export function ApplyProjectFileDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [text, setText] = useState('')
  const [prune, setPrune] = useState(false)
  const [plan, setPlan] = useState<Plan | null>(null)
  const run = useMutation({
    mutationFn: (dryRun: boolean) =>
      api<Plan>(`/config/apply?${new URLSearchParams({ ...(dryRun ? { dryRun: '1' } : {}), ...(prune ? { prune: '1' } : {}) })}`, {
        method: 'POST',
        body: text, // YAML or JSON, sent as is
      }),
    onSuccess: (res) => {
      setPlan(res)
      if (!res.dryRun) qc.invalidateQueries({ queryKey: pk.all })
    },
  })
  const applied = plan && !plan.dryRun
  return (
    <Dialog
      open
      wide
      onClose={() => !run.isPending && onClose()}
      title="Apply a project file"
      description="Paste a project file (from Download project file, or cloudify projects export). You see what changes before anything happens."
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={run.isPending}>
            {applied ? 'Close' : 'Cancel'}
          </Button>
          {!applied &&
            (plan ? (
              <Button variant={plan.changes.some((c) => c.action === 'delete') ? 'danger' : 'primary'} loading={run.isPending} disabled={!plan.changes.length} onClick={() => run.mutate(false)}>
                Apply {plan.changes.length} change{plan.changes.length === 1 ? '' : 's'}
              </Button>
            ) : (
              <Button variant="primary" loading={run.isPending} disabled={!text.trim()} onClick={() => run.mutate(true)}>
                Show changes
              </Button>
            ))}
        </>
      }
    >
      <div className="stack">
        {run.isError && (
          <Callout tone="danger" icon={IconWarning}>
            {errorMessage(run.error)}
          </Callout>
        )}
        {!plan ? (
          <>
            <Textarea className="mono" rows={14} value={text} onChange={(e) => setText(e.target.value)} placeholder={'project: shop\nenvironments: [production]\npods:\n  - name: web\n    image: nginx:1.27\n'} />
            <label className="btn btn--sm" style={{ alignSelf: 'flex-start' }}>
              <IconUpload size={16} /> Open a file
              <input
                type="file"
                accept=".yaml,.yml,.json"
                hidden
                onChange={(e) => {
                  const f = e.target.files?.[0]
                  if (f) f.text().then(setText)
                }}
              />
            </label>
            <Switch checked={prune} onChange={setPrune} label="Delete what the file leaves out" description="The project's pods (with their data) and endpoints that are not in the file." />
          </>
        ) : (
          <>
            {applied && <Callout tone="success">Applied. Pods start in the background.</Callout>}
            {plan.changes.length === 0 ? (
              <p className="muted">Nothing to change: the project matches the file.</p>
            ) : (
              <ul className="plain-list" style={{ fontSize: 13.5 }}>
                {plan.changes.map((c, i) => (
                  <li key={i} className="row" style={{ ['--gap' as string]: '8px' }}>
                    <Badge tone={TONE[c.action]}>{c.action}</Badge>
                    <span>
                      {c.kind} <strong className="mono">{c.name}</strong>
                      {c.detail && <span className="muted"> · {c.detail}</span>}
                    </span>
                  </li>
                ))}
              </ul>
            )}
            {plan.warnings.map((w, i) => (
              <Callout key={i} tone="warning" icon={IconWarning}>
                {w}
              </Callout>
            ))}
            {!applied && (
              <Button variant="ghost" size="sm" onClick={() => setPlan(null)} style={{ alignSelf: 'flex-start' }}>
                Edit the file
              </Button>
            )}
          </>
        )}
      </div>
    </Dialog>
  )
}
