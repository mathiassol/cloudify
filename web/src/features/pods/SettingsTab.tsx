import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Button, Callout, Panel, useToast } from '../../components'
import { IconInfo, IconSave } from '../../icons'
import { api } from '../../lib/api'
import { podPath, podToSpec, useTemplates, wk } from '../../lib/pods'
import type { DeployPreview, Pod, PodSpec, Template } from '../../lib/workloads'
import { HealthPanel } from './HealthPanel'
import { useAuthz } from '../../lib/session'
import { cleanParams, draftErrors, draftToSpec, hasErrors, initialParams, paramErrors, ParamsForm, SpecForm, specToDraft, type ParamValues } from './SpecForm'

export function SettingsTab({ pod }: { pod: Pod }) {
  const templates = useTemplates(!!pod.template)
  const t = templates.data?.find((x) => x.id === pod.template)
  const authz = useAuthz()
  return (
    <div className="stack">
      <HealthPanel key={JSON.stringify(pod.healthCheck ?? null)} pod={pod} canManage={authz.can('pods.manage', `pod:${pod.name}`)} />
      <Callout icon={IconInfo}>Saving the settings below recreates the pod, so it restarts. Files in volumes are kept.</Callout>
      {t && <TemplateSettings pod={pod} template={t} />}
      {/* Remount when the stored spec changes (e.g. after saving template settings). */}
      <AdvancedSettings key={JSON.stringify(podToSpec(pod))} pod={pod} fromTemplate={!!t} />
    </div>
  )
}

function useSavePod(pod: Pod) {
  const qc = useQueryClient()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const save = async (spec: PodSpec) => {
    setBusy(true)
    try {
      const r = await api<{ pod: Pod }>(podPath(pod.name), { method: 'PATCH', body: spec })
      qc.setQueryData(wk.pod(pod.name), r.pod)
      qc.invalidateQueries({ queryKey: wk.pods, exact: true })
      toast.success('Settings saved', 'The pod is restarting with the new settings.')
      return true
    } catch (e) {
      toast.error(e, 'Could not save settings')
      return false
    } finally {
      setBusy(false)
    }
  }
  return { save, busy }
}

function TemplateSettings({ pod, template }: { pod: Pod; template: Template }) {
  const [values, setValues] = useState<ParamValues>(() => initialParams(template, pod.templateParams))
  const [submitted, setSubmitted] = useState(false)
  const toast = useToast()
  const { save, busy } = useSavePod(pod)
  const [rendering, setRendering] = useState(false)
  const errs = paramErrors(template, values)

  return (
    <Panel
      title={`${template.name} settings`}
      description="The same settings you chose when deploying. Changing them re-renders the pod from the template."
      footer={
        <Button
          variant="primary"
          icon={IconSave}
          loading={busy || rendering}
          onClick={async () => {
            setSubmitted(true)
            if (hasErrors(errs)) return
            setRendering(true)
            let preview: DeployPreview
            try {
              preview = await api<DeployPreview>('/deploy/preview', { method: 'POST', body: { template: template.id, name: pod.name, params: cleanParams(template, values) } })
            } catch (e) {
              toast.error(e, 'These settings don’t work with the template')
              setRendering(false)
              return
            }
            setRendering(false)
            const { node: _node, start: _start, ...spec } = preview.spec
            void _node
            void _start
            await save({ ...spec, name: pod.name, isolation: pod.isolation, description: pod.description, labels: pod.labels, snapshots: pod.snapshots, healthCheck: pod.healthCheck ?? spec.healthCheck })
          }}
        >
          Save and restart
        </Button>
      }
    >
      <ParamsForm template={template} values={values} onChange={setValues} submitted={submitted} />
    </Panel>
  )
}

function AdvancedSettings({ pod, fromTemplate }: { pod: Pod; fromTemplate: boolean }) {
  const [draft, setDraft] = useState(() => specToDraft(podToSpec(pod)))
  const [submitted, setSubmitted] = useState(false)
  const { save, busy } = useSavePod(pod)
  const errs = draftErrors(draft, 'edit')
  const [open, setOpen] = useState(!fromTemplate)
  if (!open)
    return (
      <Panel padded>
        <div className="row row--between">
          <div className="grow">
            <div className="panel__title">Pod spec</div>
            <p className="panel__desc">Edit the image, ports, volumes and environment directly, for things the template doesn’t cover.</p>
          </div>
          <Button onClick={() => setOpen(true)}>Edit pod spec</Button>
        </div>
      </Panel>
    )
  return (
    <Panel
      title={fromTemplate ? 'Pod spec' : 'Settings'}
      description={
        fromTemplate
          ? 'The rendered spec. Edit it directly for things the template doesn’t cover; saving template settings above overwrites these edits.'
          : 'Image, resources, ports, volumes and environment. Isolation and server can’t change after creation.'
      }
      footer={
        <>
          <Button variant="ghost" onClick={() => setDraft(specToDraft(podToSpec(pod)))} disabled={busy}>
            Reset
          </Button>
          <Button
            variant={fromTemplate ? 'secondary' : 'primary'}
            icon={IconSave}
            loading={busy}
            onClick={async () => {
              setSubmitted(true)
              if (hasErrors(errs)) return
              await save({ ...draftToSpec(draft), name: pod.name, isolation: pod.isolation })
            }}
          >
            Save and restart
          </Button>
        </>
      }
    >
      <SpecForm value={draft} onChange={setDraft} mode="edit" submitted={submitted} />
    </Panel>
  )
}
