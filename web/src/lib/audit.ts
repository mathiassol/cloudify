import type { AuditEntry } from './types'

// Plain-language labels for audit actions emitted by the backend.
const LABELS: Record<string, string> = {
  'auth.login': 'Signed in',
  'auth.login_failed': 'Failed sign-in',
  'auth.mfa_failed': 'Failed two-step verification',
  'auth.recovery_code_used': 'Used a recovery code',
  'auth.password_changed': 'Changed password',
  'auth.totp_enabled': 'Turned on authenticator app',
  'auth.totp_disabled': 'Turned off authenticator app',
  'auth.recovery_regenerated': 'Generated new recovery codes',
  'auth.passkey_added': 'Added a passkey',
  'auth.passkey_removed': 'Removed a passkey',
  'auth.device_approved': 'Approved a CLI sign-in',
  'tokens.created': 'Created an access token',
  'tokens.revoked': 'Revoked an access token',
  'users.created': 'Created a user',
  'users.updated': 'Updated a user',
  'users.deleted': 'Deleted a user',
  'users.password_reset': "Reset a user's password",
  'users.2fa_reset': "Reset a user's two-step verification",
  'users.renamed_conflict': 'Renamed a duplicate username',
  'roles.created': 'Created a role',
  'roles.updated': 'Updated a role',
  'roles.deleted': 'Deleted a role',
  'invites.created': 'Created an invite',
  'invites.revoked': 'Revoked an invite',
  'invites.accepted': 'Accepted an invite',
  'settings.auth_changed': 'Changed sign-in settings',
}

export function actionLabel(action: string): string {
  return LABELS[action] ?? action
}

/** "Created a user: alice" style sentence. */
export function describeAction(e: AuditEntry): string {
  const label = actionLabel(e.action)
  return e.target ? `${label}: ${e.target}` : label
}

export function isWarning(e: AuditEntry): boolean {
  return e.severity === 'warn' || /failed/.test(e.action)
}
