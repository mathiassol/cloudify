# Introduction

Cloudify is a self-hosted deployment platform for your own Linux servers. This page explains what it does, who it is for, how it differs from a single-server panel, and what it does not do.

## What Cloudify is

You install Cloudify on a fresh Ubuntu or Debian server with one command. A short setup wizard connects your Cloudflare account, and a few minutes later your console runs at an address such as `https://console.example.dev`. From there you run apps on that server and on any other server you add.

Everything you run is a **pod**: a container, a gVisor sandbox or a full KVM virtual machine. Each pod gets a terminal, a file manager, logs, SSH and SFTP in the console. You publish a pod on your own domain with an **endpoint**: websites go out over HTTPS through Cloudflare Tunnel, so you do not open any ports, and game servers or other TCP/UDP services get their own port.

Out of the box you get:

- An app catalog with ready-made apps (Nextcloud, Immich, Vaultwarden, Jellyfin and more), templates for Minecraft, static sites, Node.js and Python apps, PostgreSQL and Redis, and the option to run any container image or a fresh Ubuntu VM.
- Docker Compose import, projects with environments, Git deploys with push-to-deploy and preview environments.
- Backups to S3-compatible storage, SFTP or another server, with database-aware dumps.
- Notifications to Discord, Slack, Telegram, ntfy, webhooks or email.
- Users, roles, one-time invite links, two-factor authentication and passkeys, and single sign-on.
- A CLI that can do everything the console can, with `--json` output for scripts and AI agents.
- Signed updates that roll back on their own when a new version is unhealthy.

## Who it is for

Cloudify is for people who want to run their own apps on their own hardware without stitching together Docker, a reverse proxy, DNS, certificates and backups by hand. Typical setups:

- One VPS that hosts a few websites and a database.
- A home server or mini PC that runs Home Assistant, Jellyfin and a Minecraft server for friends, without port forwarding.
- Two or three servers in different places (a VPS, a server at home, one at a friend's place) that back each other up.
- A small team that wants Git deploys and per-project permissions on servers they control.

You do not need to know Kubernetes. If you can open an SSH session and paste a command, you can install Cloudify.

## Equal peers, no master

Most self-hosted panels run on one server, or have one "main" server that controls the others. If that server goes down, you lose the console and often the ability to manage anything.

Cloudify has no main server. When you [add a server](/guide/add-servers), it becomes an **equal peer**:

- Every server keeps a full copy of the cluster's state (pods, endpoints, users, settings) in a replicated store. Changes made on any server reach all the others.
- Every server can serve the console and the API. With Cloudflare, every server runs a connector for the same tunnel, so the console stays online when one server is off.
- Secrets are encrypted with a cluster key that every server holds.
- Servers talk to each other over a built-in WireGuard mesh. They do not need to share a network: a server at home and a VPS form one cluster without a VPN or port forwarding.

Unplug any server and the rest keep running. With features such as [replication and failover](/features/high-availability), the pods of a lost server can come back on another one.

Read [Concepts](/guide/concepts) for a short tour of the building blocks.

## What Cloudify does not do

Cloudify is honest about its limits. Today it does not:

- **Run on anything other than Linux servers.** The installer supports Ubuntu 22.04 or newer and Debian 12 or newer, on amd64 or arm64, with systemd. It does not run inside a container without systemd, on Windows or on macOS. The CLI runs on Windows, macOS and Linux.
- **Run VM pods without hardware virtualization.** Many VPS plans do not expose KVM to the server. There, containers and sandboxes work and VM pods are disabled. See [Providers](/providers/).
- **Give you HTTPS on your own domain without some setup.** The usual path uses Cloudflare (a free account is enough) and a domain whose DNS is on Cloudflare. Servers with a public IP can serve HTTPS themselves with Let's Encrypt instead (see [Domains and endpoints](/features/domains-and-endpoints)). Without either, the console is reachable on your local network only.
- **Copy data when importing from other platforms.** Imports from Coolify, Dokploy, CapRover and Portainer bring the configuration over, not the data. To bring data along, install Cloudify on the old server and adopt its Docker containers (see [Migrate](/features/migrate)).
- **Replicate VM pods continuously.** VM pods use snapshots instead.
- **Enforce disk budgets.** Quotas watch disk use and alert you, but do not stop a pod from writing.
- **Offer a game console for VM and sandbox pods.** Typing commands into a running program works for container pods only.
- **Host your servers for you.** Cloudify is software you run on servers you rent or own. There is no hosted version.

## Next steps

1. [Install Cloudify](/guide/install) on your first server.
2. [Deploy your first app](/guide/first-app) and publish it on your domain.
3. [Add more servers](/guide/add-servers) when you want them.
