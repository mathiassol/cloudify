import { Callout, Disclosure, Field, Select, Switch, TagInput } from '../../components'
import { IconWarning } from '../../icons'
import { useAuthz } from '../../lib/session'
import type { AdvancedOptions } from '../../lib/workloads'

/** A few words per option, as the server summarises them. */
export function advancedSummary(a?: AdvancedOptions): string[] {
  if (!a) return []
  const out: string[] = []
  if (a.privileged) out.push('privileged')
  if (a.hostNetwork) out.push('host network')
  if (a.capAdd?.length) out.push(`+${a.capAdd.join(', +')}`)
  if (a.capDrop?.length) out.push(`-${a.capDrop.join(', -')}`)
  if (a.devices?.length) out.push(`devices ${a.devices.join(', ')}`)
  if (a.gpus) out.push(`${a.gpus} GPUs`)
  if (a.sysctls && Object.keys(a.sysctls).length) out.push('sysctls')
  if (a.ulimits && Object.keys(a.ulimits).length) out.push('ulimits')
  if (a.extraHosts?.length) out.push('extra hosts')
  if (a.readOnlyRootFS) out.push('read-only root')
  if (a.init) out.push('init')
  if (a.seccompUnconfined) out.push('no seccomp')
  return out
}

const pairs = (m?: Record<string, string>) => Object.entries(m ?? {}).map(([k, v]) => `${k}=${v}`)
const limits = (m?: AdvancedOptions['ulimits']) =>
  Object.entries(m ?? {}).map(([k, u]) => `${k}=${u.soft === -1 ? 'unlimited' : u.soft}${u.hard !== u.soft ? `:${u.hard === -1 ? 'unlimited' : u.hard}` : ''}`)

function parsePairs(tags: string[]): Record<string, string> | undefined {
  const out: Record<string, string> = {}
  for (const t of tags) {
    const i = t.indexOf('=')
    if (i > 0) out[t.slice(0, i).trim()] = t.slice(i + 1).trim()
  }
  return Object.keys(out).length ? out : undefined
}

function parseLimits(tags: string[]): AdvancedOptions['ulimits'] {
  const out: NonNullable<AdvancedOptions['ulimits']> = {}
  const num = (s: string) => (s === 'unlimited' ? -1 : Number(s))
  for (const t of tags) {
    const [name, val] = t.split('=')
    if (!name || !val) continue
    const [soft, hard] = val.split(':')
    const s = num(soft)
    const h = hard === undefined ? s : num(hard)
    if (Number.isFinite(s) && Number.isFinite(h)) out[name.trim()] = { soft: s, hard: h }
  }
  return Object.keys(out).length ? out : undefined
}

/** Settings → Advanced container options. Editable with the pods.advanced permission; otherwise shown read-only. */
export function AdvancedOptionsEditor({ value, onChange }: { value?: AdvancedOptions; onChange: (v: AdvancedOptions | undefined) => void }) {
  const authz = useAuthz()
  const can = authz.can('pods.advanced')
  const a = value ?? {}
  const summary = advancedSummary(value)
  if (!can && !summary.length) return null
  const set = <K extends keyof AdvancedOptions>(k: K, v: AdvancedOptions[K]) => onChange({ ...a, [k]: v })
  return (
    <Disclosure summary="Advanced container options" hint={summary.length ? summary.join(', ') : 'Devices, GPUs, host network, privileges'}>
      <div className="stack">
        <Callout tone="warning" icon={IconWarning}>
          These options reach into the server: a pod with them can affect other pods and the server itself. Use them only for apps that need hardware or the
          host network, such as media servers with a GPU or home automation.
          {!can && ' You can see them but not change them (the "Advanced container options" permission is needed).'}
        </Callout>
        <fieldset disabled={!can} className="stack" style={{ border: 0, padding: 0, margin: 0 }}>
          <div className="form-grid">
            <Field label="Devices" optional hint="Host devices, e.g. /dev/dri (Intel/AMD GPU) or /dev/ttyUSB0:/dev/ttyACM0.">
              <TagInput value={a.devices ?? []} onChange={(v) => set('devices', v.length ? v : undefined)} placeholder="/dev/dri" aria-label="Devices" />
            </Field>
            <Field label="NVIDIA GPUs" optional hint="Needs the NVIDIA container toolkit on the server.">
              <Select value={a.gpus ?? ''} onChange={(e) => set('gpus', e.target.value || undefined)}>
                <option value="">None</option>
                <option value="nvidia">All NVIDIA GPUs</option>
              </Select>
            </Field>
            <Field label="Add capabilities" optional hint="e.g. NET_ADMIN, SYS_TIME.">
              <TagInput
                value={a.capAdd ?? []}
                onChange={(v) => set('capAdd', v.length ? v : undefined)}
                placeholder="NET_ADMIN"
                aria-label="Capabilities to add"
              />
            </Field>
            <Field label="Drop capabilities" optional hint="e.g. NET_RAW, or ALL.">
              <TagInput
                value={a.capDrop ?? []}
                onChange={(v) => set('capDrop', v.length ? v : undefined)}
                placeholder="NET_RAW"
                aria-label="Capabilities to drop"
              />
            </Field>
            <Field label="Kernel settings (sysctls)" optional hint="KEY=VALUE, e.g. net.core.somaxconn=1024.">
              <TagInput value={pairs(a.sysctls)} onChange={(v) => set('sysctls', parsePairs(v))} placeholder="net.core.somaxconn=1024" aria-label="Sysctls" />
            </Field>
            <Field label="Resource limits (ulimits)" optional hint="NAME=SOFT[:HARD], e.g. nofile=4096:8192.">
              <TagInput value={limits(a.ulimits)} onChange={(v) => set('ulimits', parseLimits(v))} placeholder="nofile=4096:8192" aria-label="Ulimits" />
            </Field>
            <Field label="Extra /etc/hosts entries" optional hint="NAME:IP.">
              <TagInput
                value={a.extraHosts ?? []}
                onChange={(v) => set('extraHosts', v.length ? v : undefined)}
                placeholder="db.lan:192.168.1.20"
                aria-label="Extra hosts"
              />
            </Field>
          </div>
          <Switch
            checked={!!a.hostNetwork}
            onChange={(v) => set('hostNetwork', v || undefined)}
            label="Use the server's network"
            description="The pod listens on the server's own addresses (for apps that discover devices on the local network). It leaves its project network."
          />
          <Switch
            checked={!!a.privileged}
            onChange={(v) => set('privileged', v || undefined)}
            label="Privileged"
            description="Every capability and every host device. Avoid unless the app's documentation asks for it."
          />
          <Switch
            checked={!!a.seccompUnconfined}
            onChange={(v) => set('seccompUnconfined', v || undefined)}
            label="No seccomp filter"
            description="Turns off the system call filter Docker also applies by default. Only for apps that fail with it, such as some sandboxes and debuggers."
          />
          <Switch
            checked={!!a.readOnlyRootFS}
            onChange={(v) => set('readOnlyRootFS', v || undefined)}
            label="Read-only root filesystem"
            description="Only volumes stay writable."
          />
          <Switch
            checked={!!a.init}
            onChange={(v) => set('init', v || undefined)}
            label="Init process"
            description="Runs a small init as process 1 that reaps zombie processes."
          />
        </fieldset>
      </div>
    </Disclosure>
  )
}
