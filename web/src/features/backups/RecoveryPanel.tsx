import { useState } from 'react'
import { Button, Callout, Dialog, Field, Panel, PasswordInput, useToast } from '../../components'
import { IconDownload, IconWarning } from '../../icons'
import { downloadPost, errorMessage } from '../../lib/api'
import { relativeTime } from '../../lib/format'
import { useAuthz } from '../../lib/session'
import type { Destination } from '../../lib/backups'

/** Settings → Backups: how to rebuild the cluster if every server is lost. */
export function RecoveryPanel({ destinations }: { destinations: Destination[] }) {
  const authz = useAuthz()
  const [open, setOpen] = useState(false)
  const stored = destinations.filter((d) => d.ready && d.clusterState !== false && d.status.clusterStateAt && !d.status.clusterStateError)
  const newest = stored.map((d) => d.status.clusterStateAt!).sort().pop()
  return (
    <Panel
      title="Cluster recovery"
      description="If every server is lost, a new server can rebuild the cluster: accounts, settings, pods and backup plans. Pod data then comes back from the backups."
      actions={
        authz.owner && (
          <Button size="sm" icon={IconDownload} onClick={() => setOpen(true)}>
            Download recovery file
          </Button>
        )
      }
    >
      <div className="stack" style={{ ['--gap' as string]: '10px', fontSize: 13.5 }}>
        {destinations.length === 0 ? (
          <Callout tone="warning" icon={IconWarning}>
            Add a backup destination: Cloudify then stores a recovery file there every day, so you can rebuild from it without keeping a file yourself.
          </Callout>
        ) : stored.length ? (
          <div>
            A recovery file is stored daily at {stored.map((d) => d.name).join(', ')}
            {newest && <span className="muted"> (newest {relativeTime(newest).toLowerCase()})</span>}. To rebuild on a fresh server, install Cloudify and run{' '}
            <span className="mono">cloudifyd recover</span> with the destination’s details and its recovery key.
          </div>
        ) : (
          <div className="muted">The first daily recovery file is stored at your destinations within the hour.</div>
        )}
        <div className="muted">
          A downloaded recovery file is encrypted with a passphrase you choose. Rebuild from it with{' '}
          <span className="mono">cloudifyd setup --restore &lt;file&gt;</span>.
        </div>
      </div>
      {open && <DownloadDialog onClose={() => setOpen(false)} />}
    </Panel>
  )
}

function DownloadDialog({ onClose }: { onClose: () => void }) {
  const toast = useToast()
  const [pass, setPass] = useState('')
  const [again, setAgain] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const problem = pass.length < 12 ? 'At least 12 characters.' : pass !== again ? 'The passphrases do not match.' : ''
  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      title="Download recovery file"
      description="The file holds the cluster's keys and every secret, encrypted with this passphrase. Store the file and the passphrase separately, outside this cluster. Downloads are recorded in the audit log."
      onSubmit={async () => {
        if (problem) return
        setBusy(true)
        setErr('')
        try {
          await downloadPost('/recovery/file', { passphrase: pass }, 'cloudify-recovery.cfy')
          toast.success('Recovery file downloaded', 'Keep it somewhere safe, away from this cluster.')
          onClose()
        } catch (e) {
          setErr(errorMessage(e))
        } finally {
          setBusy(false)
        }
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" icon={IconDownload} disabled={!!problem} loading={busy}>
            Download
          </Button>
        </>
      }
    >
      <div className="stack">
        {err && (
          <Callout tone="danger" icon={IconWarning}>
            {err}
          </Callout>
        )}
        <Field label="Passphrase" hint="At least 12 characters. Without it the file cannot be opened, by you or anyone else.">
          <PasswordInput value={pass} onChange={(e) => setPass(e.target.value)} autoComplete="new-password" />
        </Field>
        <Field label="Repeat passphrase" error={again && problem === 'The passphrases do not match.' ? problem : undefined}>
          <PasswordInput value={again} onChange={(e) => setAgain(e.target.value)} autoComplete="new-password" />
        </Field>
      </div>
    </Dialog>
  )
}
