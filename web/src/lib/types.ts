// Shapes mirror internal/auth (Go). Keep in sync with models.go / *View structs.

export interface Grant {
  action: string
  resource: string
}

export interface UserView {
  id: string
  username: string
  displayName?: string
  owner: boolean
  disabled: boolean
  require2fa: boolean
  totp: boolean
  passkeys: number
  roles: string[]
  grants: Grant[]
  createdAt: string
  lastLoginAt?: string
  renamedFrom?: string
  /** Linked sign-in providers. */
  sso?: string[]
  ssoRoles?: string[]
  hasPassword?: boolean
}

export interface Me {
  user: UserView
  grants: Grant[]
  mustEnroll2fa: boolean
  recoveryCodesLeft: number
  viaToken: boolean
}

export type MfaMethod = 'totp' | 'passkey' | 'recovery'

export interface LoginResponse {
  status: 'ok' | 'mfa'
  ticket?: string
  methods?: MfaMethod[]
  user?: UserView
  mustEnroll2fa?: boolean
}

export interface Passkey {
  id: string
  name: string
  createdAt: string
  lastUsedAt?: string
}

export interface Session {
  id: string
  userId: string
  createdAt: string
  expiresAt: string
  lastSeenAt: string
  ip?: string
  userAgent?: string
  method?: string
  current: boolean
}

export interface Token {
  id: string
  name: string
  createdAt: string
  expiresAt?: string
  lastUsedAt?: string
  grants?: Grant[]
  current: boolean
}

export interface Role {
  id: string
  name: string
  description?: string
  grants: Grant[]
  createdAt: string
}

export interface Invite {
  id: string
  note?: string
  createdBy: string
  createdAt: string
  expiresAt: string
  usedAt?: string
  usedBy?: string
  require2fa?: boolean
  roles?: string[]
  grants?: Grant[]
  revoked?: boolean
}

export interface InviteInfo {
  valid: boolean
  invitedBy: string
  require2fa: boolean
  expiresAt: string
}

export interface DeviceInfo {
  userCode: string
  clientName: string
  ip: string
  createdAt: string
}

export interface AuditEntry {
  id: string
  time: string
  actor?: string
  actorId?: string
  action: string
  target?: string
  ip?: string
  node?: string
  details?: Record<string, unknown>
  severity?: string
}

export interface AuthSettings {
  require2fa: boolean
  sessionHours: number
}

export interface GrantDef {
  action: string
  group: string
  label: string
  description: string
  kind?: string
}
