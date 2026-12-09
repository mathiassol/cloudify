import { useEffect, useState } from 'react'
import { Navigate, useNavigate } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Field, Input, PageHeader, Panel, Segmented, SkeletonText, Switch, Tabs, useToast } from '../components'
import { api } from '../lib/api'
import { qk } from '../lib/queries'
import { useAuthz, useSession } from '../lib/session'
import { canUpdate } from '../lib/updates'
import type { AuthSettings } from '../lib/types'
import { CloudflarePanel } from '../features/CloudflarePanel'
import { DirectHttpsPanel } from '../features/DirectHttpsPanel'
import { SsoProvidersPanel } from '../features/SsoPanels'
import { UpdatesTab } from '../features/updates/UpdatesTab'
import { NotificationsTab } from '../features/notify/NotificationsTab'
import { BackupsTab } from '../features/backups/BackupsTab'
import { LogRetentionPanel } from '../features/pods/LogRetentionPanel'
import { RegistriesTab } from '../features/registries/RegistriesTab'
import { QuotasTab } from '../features/quotas/QuotasTab'

const PRESETS = [
  { key: '24', label: '1 day' },
  { key: '168', label: '7 days' },
  { key: '720', label: '30 days' },
  { key: 'custom', label: 'Custom' },
] as const

export type SettingsTab = 'general' | 'backups' | 'notifications' | 'registries' | 'quotas' | 'updates'

/** Settings page with sub-tabs; each tab has its own route (/settings, /settings/updates). */
export function Settings({ tab = 'general' }: { tab?: SettingsTab }) {
  const authz = useAuthz()
  const navigate = useNavigate()
  const general = authz.canAny('settings.manage')
  const updates = general || canUpdate(authz)
  if (tab === 'general' && !general && updates) return <Navigate to="/settings/updates" replace />
  return (
    <>
      <PageHeader title="Settings" description="Cluster-wide settings. Changes apply to every server." />
      <Tabs<SettingsTab>
        label="Settings sections"
        value={tab}
        onChange={(k) => navigate(k === 'general' ? '/settings' : `/settings/${k}`, { replace: true })}
        items={[
          { key: 'general', label: 'General', hidden: !general },
          { key: 'backups', label: 'Backups', hidden: !general },
          { key: 'notifications', label: 'Notifications', hidden: !general },
          { key: 'registries', label: 'Registries', hidden: !general },
          { key: 'quotas', label: 'Quotas', hidden: !general },
          { key: 'updates', label: 'Updates', hidden: !updates },
        ]}
      />
      <div className="tab-panel" role="tabpanel">
        {tab === 'general' ? <GeneralSettings /> : tab === 'backups' ? <BackupsTab /> : tab === 'notifications' ? <NotificationsTab /> : tab === 'registries' ? <RegistriesTab /> : tab === 'quotas' ? <QuotasTab /> : <UpdatesTab />}
      </div>
    </>
  )
}

function GeneralSettings() {
  const qc = useQueryClient()
  const toast = useToast()
  const { refresh } = useSession()
  const q = useQuery({ queryKey: qk.settings, queryFn: () => api<AuthSettings>('/auth/settings') })
  const [require2fa, setRequire2fa] = useState(false)
  const [hours, setHours] = useState(168)
  const [custom, setCustom] = useState(false)

  useEffect(() => {
    if (!q.data) return
    setRequire2fa(q.data.require2fa)
    setHours(q.data.sessionHours)
    setCustom(![24, 168, 720].includes(q.data.sessionHours))
  }, [q.data])

  const m = useMutation({
    mutationFn: (body: Partial<AuthSettings>) => api<AuthSettings>('/auth/settings', { method: 'PATCH', body }),
    onSuccess: (r) => {
      qc.setQueryData(qk.settings, r)
      void refresh() // turning on required 2FA may restrict the current session
      toast.success('Settings saved')
    },
    onError: (e) => toast.error(e, 'Could not save settings'),
  })

  const hoursErr = !Number.isInteger(hours) || hours < 1 || hours > 2160 ? 'Choose between 1 and 2160 hours (90 days).' : null
  const dirty = q.data && (q.data.require2fa !== require2fa || q.data.sessionHours !== hours)

  return (
    <>
      {q.isPending ? (
        <Panel padded>
          <SkeletonText lines={4} />
        </Panel>
      ) : (
        <form
          className="stack"
          style={{ ['--gap' as string]: '20px' }}
          onSubmit={(e) => {
            e.preventDefault()
            if (!hoursErr) m.mutate({ require2fa, sessionHours: hours })
          }}
        >
          <Panel title="Sign-in" description="How people prove who they are." footer={<Button type="submit" variant="primary" disabled={!dirty} loading={m.isPending}>Save changes</Button>}>
            <div className="stack" style={{ ['--gap' as string]: '24px' }}>
              <Switch
                checked={require2fa}
                onChange={setRequire2fa}
                label="Require two-step verification for everyone"
                description="People without an authenticator app or passkey must set one up at their next sign-in. The owner always needs it."
              />
              <div className="field">
                <span className="field__label">Stay signed in for</span>
                <Segmented
                  label="Session length"
                  value={custom ? 'custom' : (String(hours) as (typeof PRESETS)[number]['key'])}
                  onChange={(k) => {
                    if (k === 'custom') setCustom(true)
                    else {
                      setCustom(false)
                      setHours(Number(k))
                    }
                  }}
                  options={PRESETS.map((p) => ({ key: p.key, label: p.label }))}
                />
                {custom && (
                  <Field label="Hours" error={hoursErr} hint="Between 1 hour and 90 days." className="settings-hours">
                    <Input type="number" min={1} max={2160} value={hours} onChange={(e) => setHours(Number(e.target.value))} />
                  </Field>
                )}
                <span className="field__hint">Applies to new sign-ins. Browsers are signed out after this long.</span>
              </div>
            </div>
          </Panel>
        </form>
      )}
      <div style={{ marginTop: 20 }}>
        <SsoProvidersPanel />
        <LogRetentionPanel />
        <CloudflarePanel />
        <DirectHttpsPanel />
      </div>
    </>
  )
}
