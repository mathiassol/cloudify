import { useEffect, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Button, Field, Input, Panel, useToast } from '../../components'
import { api } from '../../lib/api'

interface LogSettings {
  retentionDays: number
  maxMBPerPod: number
}

/** Settings → General: how long pod output is kept for search. */
export function LogRetentionPanel() {
  const toast = useToast()
  const q = useQuery({ queryKey: ['logs', 'settings'], queryFn: () => api<{ settings: LogSettings }>('/logs/settings') })
  const [s, setS] = useState<LogSettings>({ retentionDays: 7, maxMBPerPod: 500 })
  useEffect(() => {
    if (q.data) setS(q.data.settings)
  }, [q.data])
  const dirty = !!q.data && JSON.stringify(s) !== JSON.stringify(q.data.settings)
  const save = useMutation({
    mutationFn: () => api('/logs/settings', { method: 'PUT', body: s }),
    onSuccess: () => {
      q.refetch()
      toast.success('Log retention saved')
    },
    onError: (e) => toast.error(e, 'Could not save'),
  })
  return (
    <Panel
      title="Pod logs"
      description="Each server keeps its pods' output for searching and downloading (a pod's Logs tab → Search history). Older output is deleted automatically."
      footer={
        <Button variant="primary" disabled={!dirty} loading={save.isPending} onClick={() => save.mutate()}>
          Save
        </Button>
      }
    >
      <div className="form-grid">
        <Field label="Keep for (days)">
          <Input type="number" min={1} max={365} value={s.retentionDays} onChange={(e) => setS({ ...s, retentionDays: Number(e.target.value) || 0 })} className="input--narrow" />
        </Field>
        <Field label="At most per pod (MB)" hint="Compressed. The oldest days go first when a pod writes more.">
          <Input type="number" min={10} max={100000} value={s.maxMBPerPod} onChange={(e) => setS({ ...s, maxMBPerPod: Number(e.target.value) || 0 })} className="input--narrow" />
        </Field>
      </div>
    </Panel>
  )
}
