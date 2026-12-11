# Hetzner

This page covers running Cloudify on Hetzner Cloud servers and Hetzner dedicated servers: choosing a server, the OS, the firewall, IPv6, virtualization, and where to paste the setup script. Read [Choosing a provider](/providers/) first for the general requirements.

## Cloud servers

### Order a server

Create the server in the Hetzner Console. The options that matter for Cloudify:

- **Location**: any. Servers in different locations can join the same cluster.
- **Image**: Ubuntu 22.04 or newer, or Debian 12 or newer.
- **Type**: at least 2 GB of RAM is a comfortable start; Cloudify itself needs 1 GB. Arm-based types work too (Cloudify supports arm64), as long as the images you want to run are built for arm64.
- **Networking**: choose **Two public IP addresses (IPv4 and IPv6)**. Cloudify's mesh between servers uses IPv4, so an IPv6-only server cannot reach your other servers directly.
- **SSH key**: add yours, so you can log in.
- **Firewalls**: attach one now or later (see below).
- **Cloud config**: paste a Cloudify setup script here to install and join on first boot (see below).

Hetzner Cloud servers have their public IPv4 on their own network interface. Cloudify sees it, so TCP and UDP endpoints on these servers work directly, with no port forwarding.

### Install the first server

Log in over SSH and run the [one-line install](/guide/install):

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
```

### Add servers with Cloud config

Hetzner runs cloud-init on its Cloud images. The **Cloud config** field on the create-server page takes a cloud-init script (up to 32 KiB).

1. In your Cloudify console, open **Nodes → Add server → Provider setup script**, choose how many servers and for how long, and copy the script. Or run `cloudify nodes add --script --name hetzner > setup.sh`.
2. In the Hetzner Console, create the server as above and paste the script into **Cloud config**.
3. Create the server. It installs Cloudify on first boot and shows up on your **Nodes** page a few minutes later.

The script starts with `#!/bin/sh`, which cloud-init runs as a shell script. Follow progress on the new server with `tail -f /var/log/cloudify-setup.log`.

When you create servers through Hetzner's API or tools instead of the Console, pass the same script as the server's user data.

### Firewall

Hetzner Cloud Firewalls are stateful: replies to connections your server opens are let through without extra rules. Once a firewall is applied, all inbound traffic that no rule allows is blocked, and outbound traffic is allowed unless you add outbound rules.

Add inbound rules for:

| Protocol | Port | Why |
|---|---|---|
| TCP | 22 | Your SSH access |
| UDP | 51820 | Direct mesh links to your other servers |
| TCP / UDP | each endpoint port you publish | Game servers and other TCP/UDP endpoints |
| TCP | 80 and 443 | Only if you use HTTPS without Cloudflare on this server |

Websites through Cloudflare Tunnel need no inbound rule. If you add outbound rules, allow at least HTTPS, DNS and UDP, or the server cannot download images, reach Cloudflare or connect to the mesh. See [the port list](/providers/#ports-for-a-provider-firewall).

### VM pods

Hetzner does not document nested virtualization for Cloud servers. Expect VM pods to be unavailable there: the installer prints `no hardware virtualization: VM pods disabled` when the server does not expose KVM. Containers and gVisor sandboxes work. For VM pods, use a dedicated server.

## Dedicated servers

Hetzner's dedicated servers are physical machines, so they have hardware virtualization and run VM pods.

### Install

Install Ubuntu or Debian with Hetzner's `installimage` from the Rescue System, as Hetzner's documentation describes. After the first boot, log in and run the one-line install, the one-time join command, or paste the setup script into a root shell.

### Firewall

The dedicated server firewall is configured in Robot under **Main functions → Servers →** your server **→ Firewall**. It works differently from the Cloud firewall:

- It is **stateless**. It does not know which packets are replies to connections your server opened. Without an extra rule, your server's own outgoing connections stop working, because the replies cannot come back in. Hetzner's firewall documentation gives a rule that allows replies to TCP connections; add it. Cloudify also needs UDP replies (DNS, STUN, the mesh), so allow inbound UDP 51820 and replies from DNS servers.
- Activating it before you add rules blocks all incoming traffic.
- By default it filters IPv4 only. IPv6 filtering is a separate option, and once on, it blocks all IPv6 traffic that no rule allows.

Then add the same inbound ports as for Cloud servers above.

## Backups on Hetzner

Hetzner Storage Boxes work as an SFTP backup destination, and Hetzner's S3-compatible object storage as an S3 destination. See [Backups](/features/backups).
