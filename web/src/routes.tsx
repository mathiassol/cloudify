// Single source of truth for app-shell pages and the sidebar.
// To add a page: append an entry. `nav` puts it in the sidebar, `requires`
// hides it (and guards the route) for users without the grant.
import type { ReactNode } from 'react'
import type { Authz } from './lib/authz'
import {
  IconAudit,
  IconDeploy,
  IconEndpoints,
  IconInvites,
  IconNodes,
  IconOverview,
  IconPods,
  IconRoles,
  IconSecrets,
  IconSettings,
  IconUsers,
  type IconComponent,
} from './icons'
import { Overview } from './pages/Overview'
import { ComingNext } from './pages/ComingNext'
import { Users } from './pages/Users'
import { UserDetail } from './pages/UserDetail'
import { Roles } from './pages/Roles'
import { Invites } from './pages/Invites'
import { Audit } from './pages/Audit'
import { Settings } from './pages/Settings'
import { Account } from './pages/Account'

export type NavGroupKey = 'workloads' | 'access' | 'system'

export const NAV_GROUPS: { key: NavGroupKey; label?: string }[] = [
  { key: 'workloads', label: 'Workloads' },
  { key: 'access', label: 'Access' },
  { key: 'system' },
]

export interface AppRoute {
  /** Path under the app shell, without leading slash ('' = index). */
  path: string
  element: ReactNode
  title: string
  nav?: { group: NavGroupKey; icon: IconComponent; label?: string; end?: boolean }
  requires?: (a: Authz) => boolean
}

export const APP_ROUTES: AppRoute[] = [
  { path: '', title: 'Overview', element: <Overview />, nav: { group: 'workloads', icon: IconOverview, end: true } },
  {
    path: 'pods',
    title: 'Pods',
    nav: { group: 'workloads', icon: IconPods },
    requires: (a) => a.canAny('pods.view'),
    element: (
      <ComingNext
        icon={IconPods}
        title="Pods"
        description="Containers and VMs running across your servers."
        detail="Start, stop and inspect pods, open a terminal, browse files and follow logs."
      />
    ),
  },
  {
    path: 'deploy',
    title: 'Deploy',
    nav: { group: 'workloads', icon: IconDeploy },
    requires: (a) => a.canAny('pods.create'),
    element: (
      <ComingNext
        icon={IconDeploy}
        title="Deploy"
        description="Launch something new from a template."
        detail="Pick a template such as Minecraft, a static site or Postgres, fill in a few settings and deploy."
      />
    ),
  },
  {
    path: 'endpoints',
    title: 'Endpoints',
    nav: { group: 'workloads', icon: IconEndpoints },
    requires: (a) => a.canAny('endpoints.view'),
    element: (
      <ComingNext
        icon={IconEndpoints}
        title="Endpoints"
        description="Public addresses that route to your pods."
        detail="Publish a pod on a domain or port and see where traffic goes."
      />
    ),
  },
  {
    path: 'secrets',
    title: 'Secrets',
    nav: { group: 'workloads', icon: IconSecrets },
    requires: (a) => a.canAny('secrets.view'),
    element: (
      <ComingNext
        icon={IconSecrets}
        title="Secrets"
        description="Encrypted values injected into pods."
        detail="Store passwords and API keys once, then hand them to pods as environment variables or files."
      />
    ),
  },
  {
    path: 'nodes',
    title: 'Nodes',
    nav: { group: 'workloads', icon: IconNodes },
    requires: (a) => a.canAny('nodes.view'),
    element: (
      <ComingNext
        icon={IconNodes}
        title="Nodes"
        description="The servers in your cluster."
        detail="See hardware and health for each server and copy the command that adds another one."
      />
    ),
  },
  { path: 'users', title: 'Users', element: <Users />, nav: { group: 'access', icon: IconUsers }, requires: (a) => a.canAny('users.view') },
  { path: 'users/:id', title: 'User', element: <UserDetail />, requires: (a) => a.canAny('users.view') },
  { path: 'roles', title: 'Roles', element: <Roles />, nav: { group: 'access', icon: IconRoles }, requires: (a) => a.canAny('roles.manage') || a.canAny('users.view') },
  { path: 'invites', title: 'Invites', element: <Invites />, nav: { group: 'access', icon: IconInvites }, requires: (a) => a.canAny('invites.manage') },
  { path: 'audit', title: 'Audit log', element: <Audit />, nav: { group: 'access', icon: IconAudit }, requires: (a) => a.canAny('audit.view') },
  { path: 'settings', title: 'Settings', element: <Settings />, nav: { group: 'system', icon: IconSettings }, requires: (a) => a.canAny('settings.manage') },
  { path: 'account', title: 'Account', element: <Account /> },
]
