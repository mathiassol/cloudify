# Choosing a provider

Cloudify runs on any server that meets a few requirements, from a cloud VPS to a mini PC at home. This page lists what a server needs, which ports matter for a provider firewall, and how to use setup scripts. The provider pages after it cover the details for [Hetzner](/providers/hetzner), [netcup](/providers/netcup), [Scaleway](/providers/scaleway), [OVHcloud](/providers/ovh) and [home servers](/providers/home-servers).

## What a server needs

- **OS image:** Ubuntu 22.04 or newer, or Debian 12 or newer. Pick the provider's plain or "minimal" image, not one with a control panel preinstalled.
- **Architecture:** amd64 (x86_64) or arm64. ARM servers work; check that the images you want to run are built for arm64.
- **Memory and disk:** at least 1 GB of RAM and 3 GB of free disk. 2 GB or more of RAM and an SSD are better for real use. See [Install](/guide/install#requirements).
- **systemd:** a full virtual machine or physical machine running systemd. The installer stops inside containers without systemd, which some cheap container-based "VPS" offers are.
- **Outbound internet access** to package mirrors, GitHub and Cloudflare.

A public IP is not required. A server without one (at home, behind CGNAT) still joins the cluster, serves websites through Cloudflare Tunnel, and reaches the other servers through the mesh relay.

## Public IPv4 and IPv6

How a server's TCP and UDP endpoints are reached depends on its public address:

- **Public IPv4 on the server's own network interface.** This is how most VPS and dedicated servers are set up. Cloudify sees the address, points DNS at it and opens the port. No port forwarding is needed. These endpoints show as **direct**.
- **Public IPv4 only on a router or NAT in front of the server.** Cloudify asks the router for a UPnP port mapping. If that fails, it sends the traffic through another server in your cluster that has a public IP. If there is none, you forward the port by hand.
- **Public IPv6.** A server with a public IPv6 address also listens for TCP and UDP endpoints on it and publishes AAAA records.

Websites (HTTP endpoints) do not depend on any of this. They go through Cloudflare Tunnel, which only needs outbound connections. On a server with a public IP you can serve HTTPS directly instead (see [Domains and endpoints](/features/domains-and-endpoints)).

## Ports for a provider firewall

Many providers put a firewall in front of your server (a "firewall", "security group" or "network firewall"). These are the ports Cloudify uses. "Inbound" means connections from the internet to your server.

| Port | Protocol | Used for | Open inbound? |
|---|---|---|---|
| 22 | TCP | Your own SSH access to the server | Yes, if you manage the server over SSH. Pod SSH does not use it. |
| 51820 | UDP | WireGuard mesh between your servers | Recommended. Without it, servers on different networks fall back to the slower relay through Cloudflare. |
| 80, 443 | TCP | HTTPS without Cloudflare (direct HTTPS) | Only if you turn on direct HTTPS for this server. Not needed for websites through Cloudflare Tunnel. |
| Your endpoint ports | TCP or UDP | TCP and UDP endpoints, for example 25565 for Minecraft | Yes, each public port you publish on this server, or that this server forwards for others as a gateway. |
| 7443 | TCP | Links between servers (mutual TLS) | No. Servers reach each other over the mesh. It only matters between servers on the same local network. |
| 7080 | TCP | The console's plain HTTP listener | No. With Cloudflare it listens on `127.0.0.1` only. In LAN-only mode it listens on every interface; keep it closed to the internet. |

Outbound, the server needs HTTPS (TCP 443) to Cloudflare, GitHub and package mirrors, DNS, and UDP to STUN servers (`stun.cloudflare.com:3478`, `stun.l.google.com:19302`) and to the other servers' port 51820.

::: tip Stateless firewalls
Some provider firewalls are stateless: they do not remember that a reply belongs to a connection your server opened. With those you need extra rules for return traffic (for example "TCP established"), or the server cannot download anything. The provider pages say which firewalls work this way.
:::

The full list of ports and paths is in [Ports and paths](/reference/ports-and-paths).

## Hardware virtualization for VM pods

VM pods run full virtual machines with KVM. A server needs hardware virtualization for them:

- **Dedicated servers** and home machines have it, as long as it is turned on in the BIOS or UEFI (often called VT-x, AMD-V or SVM).
- **VPS and cloud instances** are virtual machines themselves. They have KVM only if the provider offers nested virtualization, and most do not.

You do not have to find out in advance. The installer prints `hardware virtualization available (VM pods)` or `no hardware virtualization: VM pods disabled, containers work`, and the **Nodes** page shows KVM support per server. Containers and gVisor sandboxes work everywhere.

## Setup scripts and cloud-init

Most providers can run a script when they install a server. Cloudify's [provider setup script](/guide/add-servers#add-servers-with-a-provider-setup-script) uses this: paste it into the provider's field when you order a server, and the server installs Cloudify and joins your cluster on its first boot.

The field has different names:

| Provider | Field |
|---|---|
| Hetzner Cloud | **Cloud config** |
| Scaleway | **Cloud-init (optional)** |
| OVHcloud Public Cloud | **Post-installation script** (under advanced settings) |
| Others | "User data", "custom script", "post-install script", "startup script" |

The setup script is a plain shell script that starts with `#!/bin/sh`. Cloud-init runs scripts that start with `#!` as they are, so you can paste it into a cloud-init field without changes. It works whether the provider runs it inside its installer, at first boot, or through cloud-init.

If your provider has no such field, install the server with a supported image, log in as root and paste the setup script or the one-time join command into the shell.

Use a reusable script with approval when you store it in a provider account that others can see. See [Add servers](/guide/add-servers).

## Mixing providers

A cluster can mix any providers and home servers. Servers reach each other over the mesh, wherever they are. Two practical hints:

- Put at least one server with a public IPv4 in a cluster that has home servers. It can act as the gateway for their TCP and UDP endpoints.
- Spread servers over providers or locations if you use [replication and failover](/features/high-availability), so one outage does not take out every copy.
