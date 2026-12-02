// Security building blocks shared by first-run enrolment and the Account page.
import { useEffect, useRef, useState } from 'react'
import QRCode from 'qrcode'
import { Button, Callout, Checkbox, CodeInput, CopyButton, Field, Input, Skeleton } from '../components'
import { IconDownload, IconPasskey, IconWarning } from '../icons'
import { api, errorMessage } from '../lib/api'
import { downloadText, suggestedPasskeyName } from '../lib/format'
import type { Passkey } from '../lib/types'
import { passkeyErrorMessage, passkeysSupported, registerPasskey } from '../lib/webauthn'

function groupSecret(s: string): string {
  return s.replace(/(.{4})/g, '$1 ').trim()
}

/** Authenticator app setup: QR + manual secret + 6-digit confirmation. */
export function TotpSetup({ onDone, onCancel }: { onDone: (recoveryCodes: string[]) => void; onCancel?: () => void }) {
  const [setup, setSetup] = useState<{ secret: string; url: string } | null>(null)
  const [qr, setQr] = useState<string | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const started = useRef(false)

  const start = async () => {
    setLoadError(null)
    try {
      const s = await api<{ secret: string; url: string }>('/auth/totp/setup', { method: 'POST' })
      setSetup(s)
      // The QR tile is always light: some authenticator apps can't read inverted codes.
      const css = getComputedStyle(document.documentElement)
      setQr(
        await QRCode.toDataURL(s.url, {
          margin: 1,
          width: 360,
          errorCorrectionLevel: 'M',
          color: { dark: css.getPropertyValue('--qr-ink').trim() || '#1b1b20', light: css.getPropertyValue('--qr-tile').trim() || '#f7f7f8' },
        }),
      )
    } catch (e) {
      setLoadError(errorMessage(e))
    }
  }

  useEffect(() => {
    // Guard against StrictMode's double effect: a second setup call would replace the secret.
    if (started.current) return
    started.current = true
    void start()
  }, [])

  const confirm = async (value: string) => {
    setBusy(true)
    setError(null)
    try {
      const res = await api<{ recoveryCodes: string[] }>('/auth/totp/confirm', { method: 'POST', body: { code: value } })
      onDone(res.recoveryCodes)
    } catch (e) {
      setError(errorMessage(e))
      setCode('')
      setBusy(false)
    }
  }

  if (loadError)
    return (
      <div className="stack">
        <Callout tone="danger" icon={IconWarning}>
          {loadError}
        </Callout>
        <div className="row">
          <Button onClick={start}>Try again</Button>
          {onCancel && (
            <Button variant="ghost" onClick={onCancel}>
              Cancel
            </Button>
          )}
        </div>
      </div>
    )

  return (
    <div className="totp">
      <div className="totp__qr">
        {qr ? <img src={qr} alt="QR code for your authenticator app" width={180} height={180} /> : <Skeleton width={180} height={180} radius={12} />}
      </div>
      <div className="totp__steps">
        <ol className="steps">
          <li>
            <div className="steps__title">Scan the code</div>
            <p className="muted">
              Open an authenticator app such as 1Password, Google Authenticator or Aegis and scan the QR code.
            </p>
          </li>
          <li>
            <div className="steps__title">Or enter the key by hand</div>
            {setup ? (
              <div className="copy copy--wrap copy--groups" style={{ marginTop: 8 }}>
                <code className="copy__value">{groupSecret(setup.secret)}</code>
                <CopyButton value={setup.secret} label="Copy key" />
              </div>
            ) : (
              <Skeleton height={40} style={{ marginTop: 8 }} />
            )}
          </li>
          <li>
            <div className="steps__title">Enter the 6-digit code</div>
            <form
              className="stack"
              style={{ marginTop: 10, ['--gap' as string]: '10px' }}
              onSubmit={(e) => {
                e.preventDefault()
                if (code.length === 6) void confirm(code)
              }}
            >
              <CodeInput value={code} onChange={setCode} onComplete={confirm} error={!!error} disabled={busy || !setup} autoFocus={false} />
              {error && <div className="field__error">{error}</div>}
              <div className="row">
                <Button type="submit" variant="primary" loading={busy} disabled={code.length !== 6}>
                  Turn on
                </Button>
                {onCancel && (
                  <Button variant="ghost" onClick={onCancel} disabled={busy}>
                    Cancel
                  </Button>
                )}
              </div>
            </form>
          </li>
        </ol>
      </div>
    </div>
  )
}

/** Show-once recovery codes with copy/download and an acknowledgement. */
export function RecoveryCodes({
  codes,
  onContinue,
  continueLabel = 'Continue',
}: {
  codes: string[]
  onContinue?: () => void
  continueLabel?: string
}) {
  const [ack, setAck] = useState(false)
  const text = `Cloudify recovery codes (${location.host})\nEach code can be used once.\n\n${codes.join('\n')}\n`
  return (
    <div className="stack">
      <ul className="recovery-grid" aria-label="Recovery codes">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <div className="row">
        <CopyButton value={codes.join('\n')} label="Copy codes" withText />
        <Button variant="ghost" size="sm" icon={IconDownload} onClick={() => downloadText('cloudify-recovery-codes.txt', text)}>
          Download .txt
        </Button>
      </div>
      {onContinue && (
        <>
          <Checkbox checked={ack} onChange={setAck} label="I saved these codes somewhere safe" description="You won't be able to see them again." />
          <div>
            <Button variant="primary" disabled={!ack} onClick={onContinue}>
              {continueLabel}
            </Button>
          </div>
        </>
      )}
    </div>
  )
}

/** Name + register a passkey. */
export function PasskeyAdd({ onDone, onCancel, submitLabel = 'Create passkey' }: { onDone: (pk: Passkey) => void; onCancel?: () => void; submitLabel?: string }) {
  const [name, setName] = useState(suggestedPasskeyName)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  if (!passkeysSupported())
    return (
      <Callout tone="warning" icon={IconWarning}>
        This browser can't create passkeys. Try a current version of Chrome, Edge, Safari or Firefox.
      </Callout>
    )

  return (
    <form
      className="stack"
      onSubmit={async (e) => {
        e.preventDefault()
        setBusy(true)
        setError(null)
        try {
          onDone(await registerPasskey(name.trim() || 'Passkey'))
        } catch (err) {
          setError(passkeyErrorMessage(err))
          setBusy(false)
        }
      }}
    >
      <Field label="Passkey name" hint="Helps you recognise it later, for example the device it lives on.">
        <Input value={name} maxLength={60} onChange={(e) => setName(e.target.value)} />
      </Field>
      {error && <Callout tone="danger">{error}</Callout>}
      <div className="row">
        <Button type="submit" variant="primary" icon={IconPasskey} loading={busy}>
          {submitLabel}
        </Button>
        {onCancel && (
          <Button variant="ghost" onClick={onCancel} disabled={busy}>
            Cancel
          </Button>
        )}
      </div>
    </form>
  )
}
