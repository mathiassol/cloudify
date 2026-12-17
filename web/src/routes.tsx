// Single source of truth for app-shell pages and the sidebar.
// To add a page: append an entry. `nav` puts it in the sidebar, `requires`
// hides it (and guards the route) for users without the grant.
import { Projects } from './pages/Projects'
import { Apps } from './pages/Apps'
import { Migrate } from './pages/Migrate'
import { Repos } from './pages/Repos'
import { RepoDetail } from './pages/RepoDetail'
import { GitHubReturn } from './features/repos/Accounts'
import { ProjectDetail } from './pages/ProjectDetail'
import type { ReactNode } from 'react'
import type { Authz } from './lib/authz'
import {
  IconAudit,
  IconCommand,
  IconDeploy,
  IconDNS,
  IconEndpoints,
  IconInvites,
  IconKeySquare,
  IconApps,
  IconUpload,
  IconCode,
  IconLayer,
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
import { Pods } from './pages/Pods'
import { PodDetail } from './pages/PodDetail'
import { Deploy } from './pages/Deploy'
import { Endpoints } from './pages/Endpoints'
import { Dns } from './pages/Dns'
import { Secrets } from './pages/Secrets'
import { Nodes } from './pages/Nodes'
import { Users } from './pages/Users'
import { UserDetail } from './pages/UserDetail'
import { Roles } from './pages/Roles'
import { Invites } from './pages/Invites'
import { Audit } from './pages/Audit'
import { Settings } from './pages/Settings'
import { Account } from './pages/Account'
import { Ssh } from './pages/Ssh'
import { Cli } from './pages/Cli'
import { canUpdate } from './lib/updates'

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
  { path: 'pods', title: 'Pods', element: <Pods />, nav: { group: 'workloads', icon: IconPods }, requires: (a) => a.canAny('pods.view') },
  { path: 'pods/:id', title: 'Pod', element: <PodDetail />, requires: (a) => a.canAny('pods.view') },
  { path: 'repos', title: 'Git', element: <Repos />, nav: { group: 'workloads', icon: IconCode }, requires: (a) => a.canAny('pods.view') },
  { path: 'repos/:id', title: 'Repository', element: <RepoDetail />, requires: (a) => a.canAny('pods.view') },
  { path: 'repos/github/:step/:account', title: 'Connect GitHub', element: <GitHubReturn />, requires: (a) => a.can('pods.create') },
  { path: 'apps', title: 'Apps', element: <Apps />, nav: { group: 'workloads', icon: IconApps }, requires: (a) => a.canAny('pods.view') },
  { path: 'projects', title: 'Projects', element: <Projects />, nav: { group: 'workloads', icon: IconLayer }, requires: (a) => a.canAny('pods.view') },
  { path: 'projects/:id', title: 'Project', element: <ProjectDetail />, requires: (a) => a.canAny('pods.view') },
  { path: 'migrate', title: 'Migrate', element: <Migrate />, nav: { group: 'workloads', icon: IconUpload }, requires: (a) => a.can('pods.create') },
  { path: 'deploy', title: 'Deploy', element: <Deploy />, nav: { group: 'workloads', icon: IconDeploy }, requires: (a) => a.can('pods.create') },
  { path: 'endpoints', title: 'Endpoints', element: <Endpoints />, nav: { group: 'workloads', icon: IconEndpoints }, requires: (a) => a.canAny('endpoints.view') },
  { path: 'dns', title: 'DNS', element: <Dns />, nav: { group: 'workloads', icon: IconDNS }, requires: (a) => a.canAny('settings.manage') },
  { path: 'secrets', title: 'Secrets', element: <Secrets />, nav: { group: 'workloads', icon: IconSecrets }, requires: (a) => a.canAny('secrets.view') },
  { path: 'nodes', title: 'Nodes', element: <Nodes />, nav: { group: 'workloads', icon: IconNodes }, requires: (a) => a.can('nodes.view') },
  { path: 'users', title: 'Users', element: <Users />, nav: { group: 'access', icon: IconUsers }, requires: (a) => a.canAny('users.view') },
  { path: 'users/:id', title: 'User', element: <UserDetail />, requires: (a) => a.canAny('users.view') },
  { path: 'roles', title: 'Roles', element: <Roles />, nav: { group: 'access', icon: IconRoles }, requires: (a) => a.canAny('roles.manage') || a.canAny('users.view') },
  { path: 'invites', title: 'Invites', element: <Invites />, nav: { group: 'access', icon: IconInvites }, requires: (a) => a.canAny('invites.manage') },
  { path: 'ssh', title: 'SSH', element: <Ssh />, nav: { group: 'access', icon: IconKeySquare } },
  { path: 'audit', title: 'Audit log', element: <Audit />, nav: { group: 'access', icon: IconAudit }, requires: (a) => a.canAny('audit.view') },
  {
    path: 'settings',
    title: 'Settings',
    element: <Settings />,
    nav: { group: 'system', icon: IconSettings },
    requires: (a) => a.canAny('settings.manage') || canUpdate(a),
  },
  { path: 'cli', title: 'CLI', element: <Cli />, nav: { group: 'system', icon: IconCommand } },
  { path: 'settings/backups', title: 'Backups', element: <Settings tab="backups" />, requires: (a) => a.canAny('settings.manage') },
  { path: 'settings/notifications', title: 'Notifications', element: <Settings tab="notifications" />, requires: (a) => a.canAny('settings.manage') },
  { path: 'settings/registries', title: 'Registries', element: <Settings tab="registries" />, requires: (a) => a.canAny('settings.manage') },
  { path: 'settings/quotas', title: 'Quotas', element: <Settings tab="quotas" />, requires: (a) => a.canAny('settings.manage') },
  { path: 'settings/updates', title: 'Updates', element: <Settings tab="updates" />, requires: (a) => a.canAny('settings.manage') || canUpdate(a) },
  { path: 'account', title: 'Account', element: <Account /> },
]
