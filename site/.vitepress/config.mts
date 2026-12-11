import { readdirSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitepress'

// One sidebar entry per generated CLI page (go run ./tools/clidocs site/reference).
const cliDir = fileURLToPath(new URL('../reference/cli', import.meta.url))
const cliPages = readdirSync(cliDir)
  .filter((f) => f.endsWith('.md'))
  .map((f) => f.slice(0, -3))
  .sort()
  .map((name) => ({ text: name, link: `/reference/cli/${name}` }))

const repo = 'https://github.com/mathiassol/cloudify'
const base = process.env.DOCS_BASE || '/cloudify/'

export default defineConfig({
  title: 'Cloudify',
  description: 'Self-hosted deployments on your own servers, with no master server.',
  base,
  lang: 'en',
  cleanUrls: true,
  lastUpdated: true,
  head: [['link', { rel: 'icon', type: 'image/svg+xml', href: `${base}logo.svg` }]],
  themeConfig: {
    logo: '/logo.svg',
    search: { provider: 'local' },
    socialLinks: [{ icon: 'github', link: repo }],
    editLink: { pattern: `${repo}/edit/main/site/:path`, text: 'Suggest a change to this page' },
    footer: { message: 'Released under the license in the repository.' },
    nav: [
      { text: 'Guide', link: '/guide/introduction', activeMatch: '/guide/' },
      { text: 'Features', link: '/features/pods', activeMatch: '/features/' },
      { text: 'Providers', link: '/providers/', activeMatch: '/providers/' },
      { text: 'Reference', link: '/reference/cli', activeMatch: '/reference/' },
      { text: 'Releases', link: `${repo}/releases` },
    ],
    sidebar: {
      '/guide/': [
        {
          text: 'Getting started',
          items: [
            { text: 'Introduction', link: '/guide/introduction' },
            { text: 'Install', link: '/guide/install' },
            { text: 'Your first app', link: '/guide/first-app' },
            { text: 'Add servers', link: '/guide/add-servers' },
            { text: 'Concepts', link: '/guide/concepts' },
            { text: 'The CLI', link: '/guide/cli' },
          ],
        },
        {
          text: 'Running Cloudify',
          items: [
            { text: 'Updates', link: '/guide/updates' },
            { text: 'Troubleshooting', link: '/guide/troubleshooting' },
          ],
        },
      ],
      '/providers/': [
        {
          text: 'Where to run it',
          items: [
            { text: 'Choosing a server', link: '/providers/' },
            { text: 'Hetzner', link: '/providers/hetzner' },
            { text: 'netcup', link: '/providers/netcup' },
            { text: 'Scaleway', link: '/providers/scaleway' },
            { text: 'OVHcloud', link: '/providers/ovh' },
            { text: 'Home servers and Raspberry Pi', link: '/providers/home-servers' },
          ],
        },
      ],
      '/features/': [
        {
          text: 'Apps',
          items: [
            { text: 'Pods', link: '/features/pods' },
            { text: 'VMs and sandboxes', link: '/features/vms-and-sandboxes' },
            { text: 'Files, terminal and SSH', link: '/features/files-terminal-ssh' },
            { text: 'Compose and projects', link: '/features/compose-and-projects' },
            { text: 'App catalog', link: '/features/catalog' },
            { text: 'Git deploys', link: '/features/git-deploys' },
            { text: 'Secrets and variables', link: '/features/secrets-and-variables' },
            { text: 'Private registries', link: '/features/registries' },
            { text: 'Schedules', link: '/features/schedules' },
            { text: 'Image updates', link: '/features/image-updates' },
            { text: 'Advanced options', link: '/features/advanced-options' },
          ],
        },
        {
          text: 'Network and data',
          items: [
            { text: 'Domains and endpoints', link: '/features/domains-and-endpoints' },
            { text: 'Networking', link: '/features/networking' },
            { text: 'Backups', link: '/features/backups' },
            { text: 'High availability', link: '/features/high-availability' },
            { text: 'Health and monitoring', link: '/features/health-and-monitoring' },
            { text: 'Disaster recovery', link: '/features/recovery' },
          ],
        },
        {
          text: 'Teams and automation',
          items: [
            { text: 'Users and permissions', link: '/features/users-and-permissions' },
            { text: 'Single sign-on', link: '/features/single-sign-on' },
            { text: 'Config as code', link: '/features/config-as-code' },
            { text: 'AI agents', link: '/features/ai-agents' },
          ],
        },
        {
          text: 'Moving to Cloudify',
          items: [
            { text: 'Migrate', link: '/features/migrate' },
            { text: 'Game servers', link: '/features/game-servers' },
          ],
        },
      ],
      '/reference/': [
        {
          text: 'Reference',
          items: [
            { text: 'Ports and paths', link: '/reference/ports-and-paths' },
            { text: 'Security model', link: '/reference/security' },
          ],
        },
        { text: 'CLI', link: '/reference/cli', collapsed: false, items: cliPages },
      ],
    },
  },
})
