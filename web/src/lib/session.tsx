import { createContext, useContext, useMemo, type ReactNode } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError } from './api'
import { makeAuthz, NO_AUTHZ, type Authz } from './authz'
import type { Me } from './types'

export const ME_KEY = ['me'] as const

/** Fetches /auth/me; resolves to null when signed out. */
export async function fetchMe(): Promise<Me | null> {
  try {
    return await api<Me>('/auth/me', { quiet: true })
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return null
    throw e
  }
}

interface SessionValue {
  me: Me | null
  loading: boolean
  error: unknown
  authz: Authz
  /** Re-fetch /auth/me and wait for it (after login, enrolment, ...). */
  refresh: () => Promise<Me | null>
  /** Forget the session locally (after logout / 401). */
  clear: () => void
}

const SessionContext = createContext<SessionValue | null>(null)

export function SessionProvider({ children }: { children: ReactNode }) {
  const qc = useQueryClient()
  const q = useQuery({ queryKey: ME_KEY, queryFn: fetchMe, staleTime: 60_000, retry: 1 })
  const me = q.data ?? null

  const value = useMemo<SessionValue>(
    () => ({
      me,
      loading: q.isPending,
      error: q.error,
      authz: me ? makeAuthz(me.user.owner, me.grants ?? []) : NO_AUTHZ,
      refresh: async () => {
        const data = await qc.fetchQuery({ queryKey: ME_KEY, queryFn: fetchMe, staleTime: 0 })
        return data
      },
      clear: () => {
        qc.setQueryData(ME_KEY, null)
        qc.removeQueries({ predicate: (query) => query.queryKey[0] !== ME_KEY[0] })
      },
    }),
    [me, q.isPending, q.error, qc],
  )

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>
}

export function useSession(): SessionValue {
  const v = useContext(SessionContext)
  if (!v) throw new Error('useSession outside SessionProvider')
  return v
}

/** Convenience: the signed-in user's authz helpers. */
export function useAuthz(): Authz {
  return useSession().authz
}

/** Display name with username fallback. */
export function displayName(u: { displayName?: string; username: string }): string {
  return u.displayName?.trim() || u.username
}
