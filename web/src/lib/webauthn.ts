// Passkey ceremonies against the go-webauthn backend. The server returns
// `{publicKey: {...}}` with base64url fields, which is exactly SimpleWebAuthn's
// *OptionsJSON shape.
import {
  browserSupportsWebAuthn,
  startAuthentication,
  startRegistration,
  type PublicKeyCredentialCreationOptionsJSON,
  type PublicKeyCredentialRequestOptionsJSON,
} from '@simplewebauthn/browser'
import { api, ApiError, errorMessage } from './api'
import type { LoginResponse, Passkey } from './types'

export const passkeysSupported = (): boolean => browserSupportsWebAuthn()

interface CreationOptions {
  publicKey: PublicKeyCredentialCreationOptionsJSON
}
interface RequestOptions {
  publicKey: PublicKeyCredentialRequestOptionsJSON
}

/** Passwordless sign-in with a discoverable credential. */
export async function passkeyLogin(): Promise<LoginResponse> {
  const opts = await api<RequestOptions>('/auth/passkey/begin', { method: 'POST', quiet: true })
  const assertion = await startAuthentication({ optionsJSON: opts.publicKey })
  return api<LoginResponse>('/auth/passkey/finish', { method: 'POST', body: JSON.stringify(assertion), quiet: true })
}

/** Passkey as second factor after the password step. */
export async function passkeyMfa(ticket: string): Promise<LoginResponse> {
  const opts = await api<RequestOptions>('/auth/login/mfa/passkey/begin', { method: 'POST', body: { ticket }, quiet: true })
  const assertion = await startAuthentication({ optionsJSON: opts.publicKey })
  return api<LoginResponse>('/auth/login/mfa/passkey/finish', {
    method: 'POST',
    query: { ticket },
    body: JSON.stringify(assertion),
    quiet: true,
  })
}

/** Registers a new passkey for the signed-in user. */
export async function registerPasskey(name: string): Promise<Passkey> {
  const opts = await api<CreationOptions>('/auth/passkeys/register/begin', { method: 'POST' })
  const attestation = await startRegistration({ optionsJSON: opts.publicKey })
  return api<Passkey>('/auth/passkeys/register/finish', {
    method: 'POST',
    query: { name },
    body: JSON.stringify(attestation),
  })
}

/**
 * Maps passkey failures to calm, actionable copy. Returns null when the person
 * simply cancelled the browser prompt (nothing to show).
 */
export function passkeyErrorMessage(e: unknown): string | null {
  if (e instanceof ApiError) return errorMessage(e)
  const err = e as { name?: string; code?: string; message?: string }
  if (err?.name === 'NotAllowedError' || err?.name === 'AbortError' || err?.code === 'ERROR_CEREMONY_ABORTED')
    return null
  if (err?.name === 'InvalidStateError' || err?.code === 'ERROR_AUTHENTICATOR_PREVIOUSLY_REGISTERED')
    return 'This passkey is already registered to your account.'
  if (err?.name === 'SecurityError')
    return 'Passkeys need a secure address (HTTPS or localhost). Open the console through its proper domain.'
  return errorMessage(e)
}
