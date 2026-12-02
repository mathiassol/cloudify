import { useState } from 'react'
import { Navigate, useNavigate, useSearchParams } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Badge, Button } from '../components'
import { IconCheck, IconChevronRight, IconPasskey, IconPhone } from '../icons'
import { api } from '../lib/api'
import { useSession } from '../lib/session'
import { passkeysSupported } from '../lib/webauthn'
import { PasskeyAdd, RecoveryCodes, TotpSetup } from '../features/security'
import { AuthHeading, AuthLayout } from '../layout/AuthLayout'
import { safeNext } from '../layout/guards'

type Step = 'choose' | 'totp' | 'passkey' | 'codes' | 'passkey-done'

/** Mandatory first-run 2FA enrolment. There is no way past it except finishing or signing out. */
export function Secure() {
  const { me, refresh, clear } = useSession()
  const [params] = useSearchParams()
  const next = safeNext(params.get('next'))
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [mustEnrol] = useState(() => !!me?.mustEnroll2fa)
  const [step, setStep] = useState<Step>('choose')
  const [codes, setCodes] = useState<string[]>([])
  const [finishing, setFinishing] = useState(false)

  if (!mustEnrol) return <Navigate to={next} replace />

  const finish = async () => {
    setFinishing(true)
    await refresh()
    navigate(next, { replace: true })
  }

  const signOut = async () => {
    try {
      await api('/auth/logout', { method: 'POST', quiet: true })
    } finally {
      clear()
      qc.clear()
      navigate('/login', { replace: true })
    }
  }

  const owner = me?.user.owner

  return (
    <AuthLayout
      wide
      aside={
        <Button variant="ghost" size="sm" onClick={signOut}>
          Sign out
        </Button>
      }
    >
      {step === 'choose' && (
        <>
          <AuthHeading
            title="Secure your account"
            description={
              owner
                ? 'You hold the keys to every server in this cluster, so signing in takes a second step. Choose how you want to confirm it is you.'
                : 'This Cloudify asks for a second step at sign-in. Choose how you want to confirm it is you.'
            }
          />
          <div className="choice-list">
            <button className="choice" onClick={() => setStep('totp')}>
              <span className="choice__icon">
                <IconPhone size={24} />
              </span>
              <span className="choice__body">
                <span className="choice__title">
                  Authenticator app <Badge tone="accent">Recommended</Badge>
                </span>
                <span className="choice__desc">Enter a 6-digit code from an app on your phone. Comes with recovery codes in case you lose it.</span>
              </span>
              <IconChevronRight size={18} className="choice__chev" />
            </button>
            {passkeysSupported() && (
              <button className="choice" onClick={() => setStep('passkey')}>
                <span className="choice__icon">
                  <IconPasskey size={24} />
                </span>
                <span className="choice__body">
                  <span className="choice__title">Passkey</span>
                  <span className="choice__desc">Confirm with your fingerprint, face, device PIN or a security key.</span>
                </span>
                <IconChevronRight size={18} className="choice__chev" />
              </button>
            )}
          </div>
        </>
      )}

      {step === 'totp' && (
        <>
          <AuthHeading title="Set up your authenticator app" description="It takes about a minute. Keep this page open until you finish." />
          <TotpSetup
            onCancel={() => setStep('choose')}
            onDone={(c) => {
              setCodes(c)
              setStep('codes')
            }}
          />
        </>
      )}

      {step === 'codes' && (
        <>
          <AuthHeading
            title="Save your recovery codes"
            description="If you lose access to your authenticator app, each code lets you sign in once. Store them in a password manager or print them."
          />
          <RecoveryCodes codes={codes} onContinue={finish} continueLabel={finishing ? 'Opening Cloudify…' : 'Continue to Cloudify'} />
        </>
      )}

      {step === 'passkey' && (
        <>
          <AuthHeading title="Create a passkey" description="Your browser will ask you to confirm with your fingerprint, face, PIN or a security key." />
          <PasskeyAdd onDone={() => setStep('passkey-done')} onCancel={() => setStep('choose')} />
        </>
      )}

      {step === 'passkey-done' && (
        <>
          <div className="success-mark" aria-hidden>
            <IconCheck size={28} />
          </div>
          <AuthHeading
            title="Passkey added"
            description="Add an authenticator app as a backup too. Then you can still sign in if this device is lost, and you get recovery codes."
          />
          <div className="row">
            <Button variant="primary" onClick={() => setStep('totp')}>
              Add authenticator app
            </Button>
            <Button onClick={finish} loading={finishing}>
              Continue to Cloudify
            </Button>
          </div>
        </>
      )}
    </AuthLayout>
  )
}
