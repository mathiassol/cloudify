---
layout: home

hero:
  name: Cloudify
  text: Deploy on your own servers
  tagline: One command installs it. More servers join as equal peers, so unplugging any of them leaves the rest running.
  image:
    src: /logo.svg
    alt: Cloudify
  actions:
    - theme: brand
      text: Install
      link: /guide/install
    - theme: alt
      text: What is Cloudify?
      link: /guide/introduction
    - theme: alt
      text: Moving from another platform
      link: /features/migrate

features:
  - title: Pods with the isolation you choose
    details: Containers, gVisor sandboxes or KVM virtual machines, each with logs, a terminal, files and SSH.
    link: /features/pods
  - title: Your domains, no open ports
    details: HTTPS through Cloudflare Tunnel, or direct with Let's Encrypt. Raw TCP and UDP for game servers.
    link: /features/domains-and-endpoints
  - title: No master server
    details: Every server holds the full state. Pods move, fail over and run as replicas across servers.
    link: /features/high-availability
  - title: Ship your own code
    details: Connect a Git repository. Pushes build and deploy with zero downtime, with previews for pull requests.
    link: /features/git-deploys
  - title: Backups that restore anywhere
    details: Off-site backups with restic, database dumps, test restores and point-in-time database restore.
    link: /features/backups
  - title: For teams and agents
    details: Project permissions, single sign-on, config as code, a Terraform provider and an MCP server.
    link: /features/users-and-permissions
---
