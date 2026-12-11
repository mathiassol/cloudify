# Concepts

This page explains the building blocks of Cloudify in one short section each, with links to the pages that go deeper.

## Servers (nodes)

A server, also called a node, is a Linux machine with Cloudify installed. The console's **Nodes** page and `cloudify nodes ls` list them, with their CPU, memory, whether they support KVM, and how they reach each other.

All servers are equal peers. Each one runs the same daemon, `cloudifyd`, which serves the API and the console, runs pods, routes endpoint traffic and talks to the other servers. You can add servers on any network: they connect over a built-in WireGuard mesh and fall back to a relay through Cloudflare when no direct path works. A server can be cordoned (no new pods), drained (pods moved away) and labelled so pods can choose where they run. See [Add servers](/guide/add-servers) and [Networking](/features/networking).

## Pods

A pod is one thing you run: a website, a database, a game server, a dev box. It has an image, settings (environment variables, ports, a command), and optional persistent volumes for data that must survive restarts. Each pod runs on one server and has a unique name that you use everywhere: `cloudify logs web`, `pod:web` in permissions, `web` in endpoints.

Each pod comes with a terminal, a file manager, logs, SSH and SFTP, snapshots and backups. Pods can have health checks, scheduled tasks, image updates, and copies on other servers. See [Pods](/features/pods).

## Isolation kinds

When you create a pod you choose how strongly it is separated from the server:

- **Container** (runc): the normal choice. Fast and light, like Docker.
- **Sandbox** (gVisor): a container that runs on its own user-space kernel, for code you trust less. Needs gVisor, which the installer sets up when it can.
- **VM** (KVM): a full virtual machine with its own kernel, for example a fresh Ubuntu. Needs hardware virtualization on the server, which many VPS plans do not offer.

The **Nodes** page shows which kinds each server supports. See [VMs and sandboxes](/features/vms-and-sandboxes).

## Projects and environments

A project groups pods that belong together, such as an app, its database and its cache. Pods in a project reach each other by name over a private network, on every server, and are isolated from other projects. A project has shared variables and secrets, and you can start, stop and back it up as one.

Each project has one or more environments, such as `production` and `staging`. An environment can be copied, with or without its data. Compose files and catalog apps deploy as projects. See [Compose and projects](/features/compose-and-projects).

## Endpoints

An endpoint publishes a pod port on a hostname on one of your domains. There are three kinds:

- **Website (HTTP)**: served over HTTPS through your Cloudflare Tunnel, with no open ports. Endpoints can route by path, redirect, add headers, ask for a password or allow only some IPs.
- **TCP** and **UDP**: for game servers and other services. Cloudify opens the port on the pod's server and points DNS at it. When that server cannot accept connections, Cloudify asks your router for a port mapping (UPnP), or sends the traffic through another server in the cluster that has a public IP.

Cloudify creates and removes the DNS records itself, and keeps them up to date when a home IP changes. See [Domains and endpoints](/features/domains-and-endpoints).

## Templates and the catalog

You rarely start from an empty pod:

- **Templates** create a single pod with a few questions answered: Minecraft Java, a static website, a Node.js or Python app from Git, PostgreSQL, Redis, an Ubuntu box or VM. Use them from **Deploy** or with `cloudify deploy`.
- **Apps** in the catalog are complete apps such as Nextcloud, Vaultwarden or Immich, each a Compose file plus metadata. They deploy as a project, with health checks and backups that know where the data is. You can add community catalogs from a Git repository. Use them from **Apps** or with `cloudify apps deploy`.

See [App catalog](/features/catalog).

## The replicated store

Cloudify keeps the cluster's state (pods, endpoints, users, permissions, settings) in a small database on every server. A change made on any server is replicated to all the others, peer to peer. When two servers change the same thing at the same time, the newer change wins, using clocks that stay consistent across servers. A server that was offline catches up when it returns.

This is why there is no main server: every server has everything it needs to serve the console and keep pods running. Secrets in the store are encrypted with a cluster key, which only servers in the cluster hold. See [Recovery](/features/recovery) for rebuilding a cluster when every server is lost.

## Permissions

There is no public sign-up. The owner creates accounts or one-time invite links. A permission is a **grant**: an action on a resource, such as `pods.files.write` on `pod:mc` (may change files of the pod `mc`) or `pods.*` on `project:shop` (everything on the pods of the project `shop`). You give grants to people directly or through roles, and nobody can hand out more than they hold. Accounts can use two-factor authentication, passkeys and single sign-on. The CLI and the API use the same permissions as the person signed in. See [Users and permissions](/features/users-and-permissions).
