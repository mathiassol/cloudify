import { useEffect } from 'react'
import { Route, Routes, useLocation, useNavigate } from 'react-router'
import { onAuthError } from './lib/api'
import { useSession } from './lib/session'
import { AppShell } from './layout/AppShell'
import { RequireAuth, RequireGrant } from './layout/guards'
import { APP_ROUTES } from './routes'
import { Login } from './pages/Login'
import { Secure } from './pages/Secure'
import { InviteAccept } from './pages/InviteAccept'
import { Device } from './pages/Device'
import { NotFound } from './pages/NotFound'

export function App() {
  useAuthErrorRedirects()
  useDocumentTitle()

  return (
    <Routes>
      <Route path="/login" element={<Login />} />
      <Route path="/invite/:token" element={<InviteAccept />} />
      <Route
        path="/secure"
        element={
          <RequireAuth allowEnrolment>
            <Secure />
          </RequireAuth>
        }
      />
      <Route
        path="/device"
        element={
          <RequireAuth>
            <Device />
          </RequireAuth>
        }
      />
      <Route
        element={
          <RequireAuth>
            <AppShell />
          </RequireAuth>
        }
      >
        {APP_ROUTES.map((r) => (
          <Route
            key={r.path}
            index={r.path === ''}
            path={r.path === '' ? undefined : r.path}
            element={<RequireGrant check={r.requires}>{r.element}</RequireGrant>}
          />
        ))}
        <Route path="*" element={<NotFound />} />
      </Route>
    </Routes>
  )
}

/** Global reactions to 401 (session gone) and enroll_2fa_required. */
function useAuthErrorRedirects() {
  const navigate = useNavigate()
  const location = useLocation()
  const { clear, refresh } = useSession()
  useEffect(
    () =>
      onAuthError((err) => {
        const here = location.pathname + location.search
        if (err.code === 'unauthorized') {
          clear()
          if (!location.pathname.startsWith('/login')) navigate(`/login?next=${encodeURIComponent(here)}`, { replace: true })
        } else if (err.code === 'enroll_2fa_required') {
          void refresh()
          if (!location.pathname.startsWith('/secure')) navigate(`/secure?next=${encodeURIComponent(here)}`, { replace: true })
        }
      }),
    [navigate, location, clear, refresh],
  )
}

function useDocumentTitle() {
  const { pathname } = useLocation()
  useEffect(() => {
    const seg = pathname.split('/')[1] ?? ''
    const exact = APP_ROUTES.find((x) => x.path !== '' && x.path === pathname.replace(/^\/|\/$/g, ''))
    const r = exact ?? APP_ROUTES.find((x) => x.path.split('/')[0] === seg)
    const special: Record<string, string> = { login: 'Sign in', secure: 'Secure your account', invite: 'Join', device: 'Approve sign-in' }
    const title = special[seg] ?? r?.title
    document.title = title ? `${title} | Cloudify` : 'Cloudify'
  }, [pathname])
}
