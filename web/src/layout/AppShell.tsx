import { useEffect, useState } from 'react'
import { NavLink, Outlet, useLocation, useNavigate } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Avatar, Logo, Menu, cx, useToast } from '../components'
import { IconAccount, IconChevronDown, IconClose, IconLogout, IconMenu, IconMoon, IconSun, IconSystem } from '../icons'
import { api } from '../lib/api'
import { displayName, useSession } from '../lib/session'
import { useTheme, type ThemePref } from '../lib/theme'
import { APP_ROUTES, NAV_GROUPS } from '../routes'
import { UpdateBanner, UpdatingIndicator } from '../features/updates/UpdateBanner'
import { useVersion, vlabel } from '../lib/updates'

export function AppShell() {
  const [drawer, setDrawer] = useState(false)
  const location = useLocation()

  // Close the mobile drawer on navigation.
  useEffect(() => setDrawer(false), [location.pathname])

  useEffect(() => {
    if (!drawer) return
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && setDrawer(false)
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [drawer])

  return (
    <div className="shell">
      <header className="topbar">
        <button className="btn btn--ghost btn--icon" onClick={() => setDrawer(true)} aria-label="Open navigation" aria-expanded={drawer}>
          <IconMenu size={22} />
        </button>
        <Logo size={20} />
        <UpdatingIndicator className="topbar__updating" />
      </header>
      <div className={cx('scrim', drawer && 'is-open')} onClick={() => setDrawer(false)} aria-hidden />
      <Sidebar open={drawer} onClose={() => setDrawer(false)} />
      <main className="main" id="main">
        <UpdateBanner />
        <div className="main__inner">
          <Outlet />
        </div>
      </main>
    </div>
  )
}

function Sidebar({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { authz } = useSession()
  const items = APP_ROUTES.filter((r) => r.nav && (!r.requires || r.requires(authz)))

  return (
    <aside className={cx('sidebar', open && 'is-open')} aria-label="Primary">
      <div className="sidebar__brand">
        <Logo />
        <button className="btn btn--ghost btn--icon btn--sm sidebar__close" onClick={onClose} aria-label="Close navigation">
          <IconClose size={18} />
        </button>
      </div>
      <nav className="sidebar__nav">
        {NAV_GROUPS.map((g) => {
          const groupItems = items.filter((r) => r.nav!.group === g.key)
          if (groupItems.length === 0) return null
          return (
            <div className="nav-group" key={g.key}>
              {g.label && <div className="nav-group__label">{g.label}</div>}
              {groupItems.map((r) => {
                const Icon = r.nav!.icon
                return (
                  <NavLink key={r.path} to={`/${r.path}`} end={r.nav!.end} className="nav-link">
                    <Icon size={20} />
                    <span>{r.nav!.label ?? r.title}</span>
                  </NavLink>
                )
              })}
            </div>
          )
        })}
      </nav>
      <UpdatingIndicator className="sidebar__updating" />
      <AccountButton />
    </aside>
  )
}

const THEMES: { key: ThemePref; label: string; icon: typeof IconSun }[] = [
  { key: 'system', label: 'Match system', icon: IconSystem },
  { key: 'light', label: 'Light', icon: IconSun },
  { key: 'dark', label: 'Dark', icon: IconMoon },
]

function AccountButton() {
  const { me, clear } = useSession()
  const { pref, setPref } = useTheme()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const version = useVersion()
  if (!me) return null
  const name = displayName(me.user)

  const signOut = async () => {
    try {
      await api('/auth/logout', { method: 'POST', quiet: true })
    } catch (e) {
      toast.error(e, 'Could not sign out cleanly')
    }
    clear()
    qc.clear()
    navigate('/login', { replace: true })
  }

  return (
    <div className="sidebar__foot">
      <Menu
        placement="top"
        align="start"
        minWidth={224}
        trigger={(p) => (
          <button {...p} className="account-btn">
            <Avatar name={name} />
            <span className="account-btn__text">
              <span className="account-btn__name truncate">{name}</span>
              <span className="account-btn__user truncate">{me.user.owner ? 'Owner' : `@${me.user.username}`}</span>
            </span>
            <IconChevronDown size={16} className="account-btn__chev" />
          </button>
        )}
        items={[
          { label: 'Account', icon: IconAccount, onSelect: () => navigate('/account') },
          { separator: true },
          { heading: 'Theme' },
          ...THEMES.map((t) => ({ label: t.label, icon: t.icon, checked: pref === t.key, onSelect: () => setPref(t.key) })),
          { separator: true },
          { label: 'Sign out', icon: IconLogout, onSelect: signOut },
          { separator: true, hidden: !version.data },
          { heading: <span className="menu-version">Cloudify {vlabel(version.data?.version)}</span>, hidden: !version.data },
        ]}
      />
    </div>
  )
}
