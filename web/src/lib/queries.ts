import { useQuery } from '@tanstack/react-query'
import { api } from './api'
import type { Role, UserView } from './types'

export const qk = {
  users: ['users'] as const,
  user: (id: string) => ['users', id] as const,
  roles: ['roles'] as const,
  invites: ['invites'] as const,
  sessions: ['sessions'] as const,
  passkeys: ['passkeys'] as const,
  tokens: ['tokens'] as const,
  settings: ['settings'] as const,
  audit: ['audit'] as const,
}

export function useRoles(enabled = true) {
  return useQuery({ queryKey: qk.roles, queryFn: () => api<{ roles: Role[] }>('/roles').then((r) => r.roles ?? []), enabled })
}

export function useUsers(enabled = true) {
  return useQuery({ queryKey: qk.users, queryFn: () => api<{ users: UserView[] }>('/users').then((r) => r.users ?? []), enabled })
}
