import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Badge,
  Button,
  Callout,
  Checkbox,
  Dialog,
  EmptyState,
  Field,
  Input,
  Menu,
  Panel,
  PasswordInput,
  Segmented,
  Select,
  Switch,
  Table,
  useConfirm,
  useToast,
  type Column,
  type Tone,
} from '../../components'
import { IconAdd, IconCheck, IconEdit, IconMore, IconSend, IconTrash, IconWarning } from '../../icons'
import { api, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'

type ChannelType = 'discord' | 'slack' | 'telegram' | 'ntfy' | 'webhook' | 'email'
type Severity = 'info' | 'warning' | 'critical'

interface Channel {
  id: string
  name: string
  type: ChannelType
  settings?: Record<string, string>
  categories?: string[]
  minSeverity: Severity
  recoveries: boolean
  quiet?: { start: string; end: string; timeZone: string }
  enabled: boolean
  target: string
  lastSentAt?: string
  lastError?: string
  mailRelay?: boolean
  projects?: string[]
  pods?: string[]
}

interface Entry {
  id: string
  time: string
  kind: string
  category: string
  severity: Severity
  title: string
  message?: string
  resolved?: boolean
  node: string
  link?: string
  deliveries: { channel: string; name: string; ok: boolean; error?: string; held?: boolean }[]
}

interface Overview {
  channels: Channel[]
  history: Entry[]
  categories: string[]
}

const TYPES: { key: ChannelType; label: string; hint: string }[] = [
  { key: 'discord', label: 'Discord', hint: 'Server settings → Integrations → Webhooks → New webhook → Copy webhook URL.' },
  { key: 'slack', label: 'Slack', hint: 'Create an app with Incoming Webhooks enabled, add it to a channel and copy the webhook URL.' },
  { key: 'telegram', label: 'Telegram', hint: 'Create a bot with @BotFather for the token. Send the bot a message, then open api.telegram.org/bot<token>/getUpdates to find your chat id.' },
  { key: 'ntfy', label: 'ntfy', hint: 'Push notifications to your phone: the topic URL, e.g. https://ntfy.sh/my-secret-topic or your own ntfy server.' },
  { key: 'webhook', label: 'Webhook', hint: 'Cloudify POSTs JSON (event, severity, title, message, url). With a signing secret, X-Cloudify-Signature carries an HMAC-SHA256 of the body.' },
  { key: 'email', label: 'Email', hint: 'Any SMTP server: your provider, Gmail (app password), Fastmail, Postmark, Resend…' },
]
const typeLabel = (t: string) => TYPES.find((x) => x.key === t)?.label ?? t

const CATEGORY_LABELS: Record<string, string> = {
  pods: 'Pods (crashes, failed health checks)',
  endpoints: 'Endpoints (website or game address unreachable)',
  servers: 'Servers (offline, back online)',
  disk: 'Disk space',
  backups: 'Backups',
  updates: 'Cloudify updates',
  security: 'Security (SSH logins, unknown SSH keys)',
}

const list = (v: string) =>
  v
    .split(',')
    .map((x) => x.trim())
    .filter(Boolean)

const SEV_TONE: Record<Severity, Tone> = { info: 'accent', warning: 'warning', critical: 'danger' }

/** Settings → Notifications. */
export function NotificationsTab() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [editing, setEditing] = useState<Channel | 'new' | null>(null)
  const q = useQuery({ queryKey: ['notifications'], queryFn: () => api<Overview>('/notifications'), refetchInterval: 15000 })
  const refresh = () => qc.invalidateQueries({ queryKey: ['notifications'] })

  const test = useMutation({
    mutationFn: (ch: Channel) => api(`/notifications/channels/${encodeURIComponent(ch.id)}/test`, { method: 'POST' }),
    onSuccess: (_, ch) => {
      refresh()
      toast.success('Test sent', `Check ${ch.name}.`)
    },
    onError: (e) => toast.error(e, 'Test failed'),
  })
  const toggle = useMutation({
    mutationFn: (ch: Channel) => api(`/notifications/channels/${encodeURIComponent(ch.id)}`, { method: 'PATCH', body: { enabled: !ch.enabled } }),
    onSuccess: refresh,
  })
  const remove = (ch: Channel) =>
    confirm({
      title: `Delete ${ch.name}?`,
      description: 'Cloudify stops sending notifications there.',
      confirmLabel: 'Delete channel',
      variant: 'danger',
      onConfirm: async () => {
        await api(`/notifications/channels/${encodeURIComponent(ch.id)}`, { method: 'DELETE' })
        refresh()
      },
    })

  const chanCols: Column<Channel>[] = [
    {
      key: 'name',
      header: 'Channel',
      primary: true,
      render: (c) => (
        <div style={{ minWidth: 0 }}>
          <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
            <span style={{ fontWeight: 550 }} className="truncate">
              {c.name}
            </span>
            <Badge>{typeLabel(c.type)}</Badge>
            {!c.enabled && <Badge>Paused</Badge>}
          </div>
          <div className="muted mono truncate" style={{ fontSize: 12 }}>
            {c.target}
          </div>
        </div>
      ),
    },
    {
      key: 'what',
      header: 'Sends',
      render: (c) => (
        <span style={{ fontSize: 13 }}>
          {c.categories?.length ? c.categories.join(', ') : 'Everything'}
          <span className="muted"> · {c.minSeverity === 'info' ? 'all levels' : c.minSeverity === 'warning' ? 'warnings and up' : 'critical only'}</span>
        </span>
      ),
    },
    {
      key: 'status',
      header: 'Last delivery',
      render: (c) =>
        c.lastError ? (
          <span className="field__error" title={c.lastError} style={{ fontSize: 13 }}>
            Failed: {c.lastError.length > 60 ? c.lastError.slice(0, 60) + '…' : c.lastError}
          </span>
        ) : c.lastSentAt ? (
          <span className="muted">{relativeTime(c.lastSentAt)}</span>
        ) : (
          <span className="muted">Nothing sent yet</span>
        ),
    },
    {
      key: 'actions',
      header: 'Actions',
      actions: true,
      render: (c) => (
        <div className="row" style={{ ['--gap' as string]: '4px', flexWrap: 'nowrap' }}>
          <Button size="sm" variant="ghost" loading={test.isPending && test.variables?.id === c.id} onClick={() => test.mutate(c)}>
            Test
          </Button>
          <Menu
            trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${c.name}`} />}
            items={[
              { label: 'Edit', icon: IconEdit, onSelect: () => setEditing(c) },
              { label: c.enabled ? 'Pause' : 'Resume', icon: IconCheck, onSelect: () => toggle.mutate(c) },
              { label: 'Delete', icon: IconTrash, danger: true, onSelect: () => remove(c) },
            ]}
          />
        </div>
      ),
    },
  ]

  const histCols: Column<Entry>[] = [
    {
      key: 'what',
      header: 'Notification',
      primary: true,
      render: (e) => (
        <div style={{ minWidth: 0 }}>
          <div className="row" style={{ ['--gap' as string]: '8px', flexWrap: 'nowrap' }}>
            {e.resolved ? <Badge tone="success">Resolved</Badge> : <Badge tone={SEV_TONE[e.severity]}>{e.severity}</Badge>}
            <span className="truncate" style={{ fontWeight: 550 }}>
              {e.title}
            </span>
          </div>
          {e.message && (
            <div className="muted truncate" style={{ fontSize: 12.5 }} title={e.message}>
              {e.message}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'sent',
      header: 'Delivered to',
      render: (e) =>
        e.deliveries?.length ? (
          <span style={{ fontSize: 13 }}>
            {e.deliveries.map((d, i) => (
              <span key={d.channel} title={d.held ? "Held back by the channel's quiet hours" : d.error} className={d.ok || d.held ? (d.held ? 'muted' : undefined) : 'field__error'}>
                {i > 0 && ', '}
                {d.name}
                {d.held ? ' (quiet hours)' : !d.ok && ' (failed)'}
              </span>
            ))}
          </span>
        ) : (
          <span className="muted">No matching channel</span>
        ),
    },
    { key: 'node', header: 'From', hideOnMobile: true, render: (e) => <span className="muted">{e.node}</span> },
    { key: 'time', header: 'When', render: (e) => <span title={new Date(e.time).toLocaleString()}>{relativeTime(e.time)}</span> },
  ]

  return (
    <div className="stack" style={{ ['--gap' as string]: '24px' }}>
      <Panel
        flush
        title="Notification channels"
        description="Where Cloudify tells you about crashed pods, offline servers, full disks, failed backups and updates."
        actions={
          <Button size="sm" icon={IconAdd} onClick={() => setEditing('new')}>
            Add channel
          </Button>
        }
      >
        {q.isError ? (
          <EmptyState compact icon={IconWarning} title="Could not load notifications" description={errorMessage(q.error)} />
        ) : (
          <Table
            caption="Notification channels"
            columns={chanCols}
            rows={q.data?.channels}
            loading={q.isPending}
            rowKey={(c) => c.id}
            empty={
              <EmptyState
                compact
                icon={IconSend}
                title="No channels yet"
                description="Add Discord, Slack, Telegram, ntfy, a webhook or email to hear about problems before your users do."
                actions={
                  <Button icon={IconAdd} onClick={() => setEditing('new')}>
                    Add channel
                  </Button>
                }
              />
            }
          />
        )}
      </Panel>
      <Panel flush title="Recent notifications" description="Everything Cloudify reported in the last 30 days, from every server.">
        <Table
          caption="Recent notifications"
          columns={histCols}
          rows={q.data?.history}
          loading={q.isPending}
          rowKey={(e) => e.id}
          empty={<EmptyState compact icon={IconCheck} title="All quiet" description="Nothing to report so far." />}
        />
      </Panel>
      {editing && <ChannelDialog channel={editing === 'new' ? null : editing} categories={q.data?.categories ?? []} onClose={() => setEditing(null)} />}
      {confirmNode}
    </div>
  )
}

function ChannelDialog({
  channel,
  categories,
  onClose,
  personal,
  types,
}: {
  channel: Channel | null
  categories: string[]
  onClose: () => void
  /** One of the signed-in person's own channels (Account → My notifications). */
  personal?: boolean
  /** Types to offer (personal channels have fewer). */
  types?: string[]
}) {
  const qc = useQueryClient()
  const toast = useToast()
  const isNew = !channel
  const offered = TYPES.filter((t) => !types || types.includes(t.key))
  const [type, setType] = useState<ChannelType>(channel?.type ?? offered[0]?.key ?? 'discord')
  const [mailRelay, setMailRelay] = useState(!!channel?.mailRelay)
  const [projects, setProjects] = useState((channel?.projects ?? []).join(', '))
  const [podsOnly, setPodsOnly] = useState((channel?.pods ?? []).join(', '))
  const [name, setName] = useState(channel?.name ?? '')
  const [settings, setSettings] = useState<Record<string, string>>(channel?.settings ?? { smtpTls: 'starttls' })
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const [cats, setCats] = useState<string[]>(channel?.categories ?? [])
  const [minSev, setMinSev] = useState<Severity>(channel?.minSeverity ?? 'warning')
  const [recoveries, setRecoveries] = useState(channel?.recoveries ?? true)
  const [quiet, setQuiet] = useState(!!channel?.quiet)
  const [quietStart, setQuietStart] = useState(channel?.quiet?.start ?? '22:00')
  const [quietEnd, setQuietEnd] = useState(channel?.quiet?.end ?? '07:00')
  const [quietTZ, setQuietTZ] = useState(channel?.quiet?.timeZone ?? (Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'))
  const setS = (k: string, v: string) => setSettings((s) => ({ ...s, [k]: v }))
  const setX = (k: string, v: string) => setSecrets((s) => ({ ...s, [k]: v }))
  const body = () => ({
    name: name.trim(),
    type,
    settings,
    secrets: Object.fromEntries(Object.entries(secrets).filter(([, v]) => v.trim())),
    categories: cats,
    minSeverity: minSev,
    recoveries,
    quiet: quiet ? { start: quietStart, end: quietEnd, timeZone: quietTZ } : { start: '', end: '', timeZone: '' },
    ...(personal ? { projects: list(projects), pods: list(podsOnly) } : type === 'email' ? { mailRelay } : {}),
  })
  const base = personal ? '/my/notifications' : '/notifications/channels'

  const save = useMutation({
    mutationFn: () =>
      isNew ? api(base, { method: 'POST', body: body() }) : api(`${base}/${encodeURIComponent(channel!.id)}`, { method: 'PATCH', body: body() }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: personal ? ['my-notifications'] : ['notifications'] })
      toast.success(isNew ? 'Channel added' : 'Channel saved')
      onClose()
    },
  })
  const test = useMutation({ mutationFn: () => api('/notifications/test', { method: 'POST', body: body() }) })
  const keep = !isNew ? 'Leave empty to keep the current value' : undefined
  const hint = TYPES.find((t) => t.key === type)?.hint

  return (
    <Dialog
      open
      onClose={() => !save.isPending && onClose()}
      title={isNew ? 'Add notification channel' : `Edit ${channel!.name}`}
      wide
      onSubmit={() => save.mutate()}
      footer={
        <>
          {isNew && !personal && (
            <Button variant="ghost" icon={IconSend} loading={test.isPending} onClick={() => test.mutate()} style={{ marginRight: 'auto' }}>
              Send test
            </Button>
          )}
          <Button variant="ghost" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending}>
            {isNew ? 'Add channel' : 'Save'}
          </Button>
        </>
      }
    >
      <div className="stack">
        {(save.isError || test.isError) && (
          <Callout tone="danger" icon={IconWarning} title={save.isError ? 'Could not save' : 'Test failed'}>
            {errorMessage(save.error ?? test.error)}
          </Callout>
        )}
        {test.isSuccess && !test.isError && (
          <Callout tone="success" icon={IconCheck} title="Test sent">
            Check that it arrived, then add the channel.
          </Callout>
        )}
        {isNew && (
          <Field label="Type">
            <Select value={type} onChange={(e) => setType(e.target.value as ChannelType)}>
              {offered.map((t) => (
                <option key={t.key} value={t.key}>
                  {t.label}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {hint && <div className="muted" style={{ fontSize: 13, marginTop: -6 }}>{hint}</div>}
        <Field label="Name" optional>
          <Input value={name} onChange={(e) => setName(e.target.value)} placeholder={typeLabel(type)} />
        </Field>

        {(type === 'discord' || type === 'slack' || type === 'webhook') && (
          <Field label="Webhook URL" hint={keep}>
            <PasswordInput value={secrets.url ?? ''} onChange={(e) => setX('url', e.target.value)} placeholder="https://…" autoComplete="off" />
          </Field>
        )}
        {type === 'webhook' && (
          <Field label="Signing secret" optional hint={keep ?? 'Adds an X-Cloudify-Signature header so your endpoint can verify requests.'}>
            <PasswordInput value={secrets.signing ?? ''} onChange={(e) => setX('signing', e.target.value)} autoComplete="off" />
          </Field>
        )}
        {type === 'ntfy' && (
          <>
            <Field label="Topic URL" hint={keep}>
              <PasswordInput value={secrets.url ?? ''} onChange={(e) => setX('url', e.target.value)} placeholder="https://ntfy.sh/my-secret-topic" autoComplete="off" />
            </Field>
            <Field label="Access token" optional hint={keep ?? 'Only for protected topics.'}>
              <PasswordInput value={secrets.token ?? ''} onChange={(e) => setX('token', e.target.value)} autoComplete="off" />
            </Field>
          </>
        )}
        {type === 'telegram' && (
          <div className="form-grid">
            <Field label="Bot token" hint={keep}>
              <PasswordInput value={secrets.token ?? ''} onChange={(e) => setX('token', e.target.value)} placeholder="123456:ABC…" autoComplete="off" />
            </Field>
            <Field label="Chat id">
              <Input mono value={settings.chatId ?? ''} onChange={(e) => setS('chatId', e.target.value)} placeholder="123456789" />
            </Field>
          </div>
        )}
        {type === 'email' && personal && (
          <Field label="Your email address" hint="Sent through the email server your admin set up.">
            <Input type="email" value={settings.to ?? ''} onChange={(e) => setS('to', e.target.value)} placeholder="you@example.com" />
          </Field>
        )}
        {type === 'email' && !personal && (
          <>
            <div className="form-grid">
              <Field label="SMTP server">
                <Input value={settings.smtpHost ?? ''} onChange={(e) => setS('smtpHost', e.target.value)} placeholder="smtp.example.com" />
              </Field>
              <Field label="Port" optional hint="Default: 587, or 465 for TLS">
                <Input value={settings.smtpPort ?? ''} onChange={(e) => setS('smtpPort', e.target.value)} placeholder="587" />
              </Field>
            </div>
            <div className="form-grid">
              <Field label="Username" optional>
                <Input value={settings.smtpUser ?? ''} onChange={(e) => setS('smtpUser', e.target.value)} autoComplete="off" />
              </Field>
              <Field label="Password" optional hint={keep}>
                <PasswordInput value={secrets.password ?? ''} onChange={(e) => setX('password', e.target.value)} autoComplete="new-password" />
              </Field>
            </div>
            <div className="field">
              <span className="field__label">Encryption</span>
              <Segmented
                label="Encryption"
                value={settings.smtpTls || 'starttls'}
                onChange={(v) => setS('smtpTls', v)}
                options={[
                  { key: 'starttls', label: 'STARTTLS' },
                  { key: 'tls', label: 'TLS' },
                  { key: 'none', label: 'None' },
                ]}
              />
            </div>
            <div className="form-grid">
              <Field label="From">
                <Input value={settings.from ?? ''} onChange={(e) => setS('from', e.target.value)} placeholder="cloudify@example.com" />
              </Field>
              <Field label="To" hint="Separate several with commas">
                <Input value={settings.to ?? ''} onChange={(e) => setS('to', e.target.value)} placeholder="you@example.com" />
              </Field>
            </div>
            <Switch
              checked={mailRelay}
              onChange={setMailRelay}
              label="Also send people's personal emails"
              description="Lets each person get their own alerts by email (Account → My notifications), sent through this SMTP server."
            />
          </>
        )}
        {personal && (
          <div className="form-grid">
            <Field label="Only about these projects" optional hint="Comma separated. Empty: everything you can see.">
              <Input mono value={projects} onChange={(e) => setProjects(e.target.value)} placeholder="shop, blog" />
            </Field>
            <Field label="Only about these pods" optional hint="Comma separated.">
              <Input mono value={podsOnly} onChange={(e) => setPodsOnly(e.target.value)} placeholder="web, api" />
            </Field>
          </div>
        )}

        <div className="field">
          <span className="field__label">Send</span>
          <div className="notify-cats">
            <Checkbox checked={cats.length === 0} onChange={() => setCats([])} label="Everything" />
            {categories.map((c) => (
              <Checkbox
                key={c}
                checked={cats.includes(c)}
                onChange={(v) => setCats((cs) => (v ? [...cs, c] : cs.filter((x) => x !== c)))}
                label={CATEGORY_LABELS[c] ?? c}
              />
            ))}
          </div>
        </div>
        <div className="field">
          <span className="field__label">Importance</span>
          <Segmented<Severity>
            label="Minimum importance"
            value={minSev}
            onChange={setMinSev}
            options={[
              { key: 'info', label: 'Everything' },
              { key: 'warning', label: 'Warnings and up' },
              { key: 'critical', label: 'Critical only' },
            ]}
          />
        </div>
        <Switch checked={recoveries} onChange={setRecoveries} label="Also say when things are back to normal" />
        <Switch
          checked={quiet}
          onChange={setQuiet}
          label="Quiet hours"
          description="Only critical alerts (a server offline, a pod that keeps failing) are sent during this time. The rest is listed under Recent notifications."
        />
        {quiet && (
          <div className="form-grid">
            <Field label="From">
              <Input type="time" value={quietStart} onChange={(e) => setQuietStart(e.target.value)} className="input--narrow" />
            </Field>
            <Field label="Until">
              <Input type="time" value={quietEnd} onChange={(e) => setQuietEnd(e.target.value)} className="input--narrow" />
            </Field>
            <Field label="Time zone">
              <Input mono value={quietTZ} onChange={(e) => setQuietTZ(e.target.value)} placeholder="Europe/Oslo" />
            </Field>
          </div>
        )}
      </div>
    </Dialog>
  )
}

/** Account → My notifications: alerts about what you can see, sent only to you. */
export function MyNotificationsPanel() {
  const qc = useQueryClient()
  const toast = useToast()
  const [confirm, confirmNode] = useConfirm()
  const [editing, setEditing] = useState<Channel | null | 'new'>(null)
  const q = useQuery({
    queryKey: ['my-notifications'],
    queryFn: () => api<{ channels: Channel[]; types: string[]; categories: string[] }>('/my/notifications'),
  })
  const test = useMutation({
    mutationFn: (ch: Channel) => api(`/my/notifications/${encodeURIComponent(ch.id)}/test`, { method: 'POST' }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['my-notifications'] })
      toast.success('Test sent')
    },
    onError: (e) => {
      qc.invalidateQueries({ queryKey: ['my-notifications'] })
      toast.error(e, 'Test failed')
    },
  })
  const columns: Column<Channel>[] = [
    {
      key: 'name',
      header: 'Channel',
      primary: true,
      render: (ch) => (
        <div style={{ minWidth: 0 }}>
          <strong>{ch.name}</strong> <span className="muted">· {typeLabel(ch.type)}</span>
          <div className="muted truncate" style={{ fontSize: 12.5 }}>
            {[ch.target, ch.projects?.length ? `projects ${ch.projects.join(', ')}` : '', ch.pods?.length ? `pods ${ch.pods.join(', ')}` : ''].filter(Boolean).join(' · ')}
          </div>
        </div>
      ),
    },
    {
      key: 'status',
      header: 'Status',
      render: (ch) =>
        !ch.enabled ? <Badge>Paused</Badge> : ch.lastError ? <Badge tone="danger">Failing</Badge> : ch.lastSentAt ? <span className="muted">Sent {relativeTime(ch.lastSentAt)}</span> : <span className="muted">Nothing sent yet</span>,
    },
    {
      key: 'actions',
      header: '',
      actions: true,
      render: (ch) => (
        <Menu
          trigger={(t) => <Button {...t} variant="ghost" size="sm" iconOnly icon={IconMore} aria-label={`Actions for ${ch.name}`} />}
          items={[
            { label: 'Send test', icon: IconSend, onSelect: () => test.mutate(ch) },
            { label: 'Edit', icon: IconEdit, onSelect: () => setEditing(ch) },
            {
              label: 'Delete',
              icon: IconTrash,
              danger: true,
              onSelect: () =>
                confirm({
                  title: `Delete ${ch.name}?`,
                  confirmLabel: 'Delete',
                  variant: 'danger',
                  onConfirm: async () => {
                    await api(`/my/notifications/${encodeURIComponent(ch.id)}`, { method: 'DELETE' })
                    qc.invalidateQueries({ queryKey: ['my-notifications'] })
                  },
                }),
            },
          ]}
        />
      ),
    },
  ]
  return (
    <Panel
      title="My notifications"
      description="Get alerts about the pods and servers you can see, on your own phone or inbox. Nobody else receives them."
      actions={
        q.data && (
          <Button size="sm" icon={IconAdd} onClick={() => setEditing('new')}>
            Add channel
          </Button>
        )
      }
      flush={!!q.data?.channels.length}
    >
      {q.isError ? (
        <Callout tone="danger" icon={IconWarning}>
          {errorMessage(q.error)}
        </Callout>
      ) : q.data && q.data.channels.length > 0 ? (
        <Table caption="My notification channels" columns={columns} rows={q.data.channels} rowKey={(c) => c.id} />
      ) : (
        <p className="muted" style={{ margin: 0, fontSize: 13.5 }}>
          No channels yet. ntfy and Telegram send push notifications to your phone{q.data?.types.includes('email') ? '; email works too' : ''}.
        </p>
      )}
      {editing && q.data && (
        <ChannelDialog channel={editing === 'new' ? null : editing} categories={q.data.categories} types={q.data.types} personal onClose={() => setEditing(null)} />
      )}
      {confirmNode}
    </Panel>
  )
}
