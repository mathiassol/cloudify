# Scaleway

This page covers running Cloudify on Scaleway Instances and Elastic Metal servers: creating an Instance with a setup script, security groups, IP addresses and VM pods. Read [Choosing a provider](/providers/) first for the general requirements.

Cloudify runs on a Scaleway Instance in Warsaw; this setup is tested on a real server.

## Create an Instance

In the Scaleway console, open **CPU & GPU Instances** in the **Compute** section and create an Instance:

- **Availability Zone**: any. Instances in different zones, or at other providers, can join the same cluster.
- **Type**: at least 2 GB of RAM is a comfortable start; Cloudify itself needs 1 GB.
- **Image**: Ubuntu 22.04 or newer, or Debian 12 or newer.
- **IP addresses**: keep a public IPv4. Add IPv6 if you want endpoints to be reachable over IPv6 too.
- **SSH key**: add yours, so you can log in.
- **Cloud-init (optional)**: paste a Cloudify setup script here to install and join on first boot (see below).

On Scaleway Instances, the public IPv4 is on the Instance's own network interface. Cloudify sees it, so TCP and UDP endpoints work directly, without port forwarding. A public IPv6 address is detected too, and endpoints also get an AAAA record.

### Install the first server

Log in over SSH and run the [one-line install](/guide/install):

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
```

### Add servers with cloud-init

Scaleway's Linux images come with cloud-init, and the Instance's user data is passed to it.

1. In your Cloudify console, open **Nodes → Add server → Provider setup script** and copy the script, or run `cloudify nodes add --script --name scaleway > setup.sh`.
2. When creating the Instance, under **Cloud-init (optional)**, click the toggle to unlock the text field and paste the script.
3. Finish creating the Instance. It installs Cloudify on first boot and shows up on your **Nodes** page a few minutes later.

The script starts with `#!/bin/sh`, which cloud-init runs as a shell script. Scaleway accepts user data as plain text only, so paste it as it is. Follow progress on the new server with `tail -f /var/log/cloudify-setup.log`.

With the Scaleway CLI, pass the file as cloud-init user data:

```sh
scw instance server create type=<type> cloud-init=@setup.sh
```

## Security groups

Scaleway filters Instance traffic with security groups. Points that matter for Cloudify:

- The **default security group** that Scaleway creates in each Availability Zone is **stateless**: it does not let replies through on its own. If you set its inbound policy to drop, your server's own outgoing connections (downloads, Cloudflare, the mesh) stop working unless you add matching inbound rules.
- Security groups you create yourself are **stateful** by default. Replies to your server's own connections are allowed automatically.
- Scaleway recommends dropping inbound traffic by default and allowing only what you need.
- SMTP ports are blocked by default. You can enable them in the security group's settings if a pod has to send email directly.

The simplest safe setup: create a new security group (stateful), set the default inbound policy to **Drop** and outbound to **Accept**, add these inbound rules, and apply it to your Cloudify Instances:

| Protocol | Port | Why |
|---|---|---|
| TCP | 22 | Your SSH access |
| UDP | 51820 | Direct mesh links to your other servers |
| TCP / UDP | each endpoint port you publish | Game servers and other TCP/UDP endpoints |
| TCP | 80 and 443 | Only if you use HTTPS without Cloudflare on this server |

Websites through Cloudflare Tunnel need no inbound rule.

## VM pods

Scaleway does not document nested virtualization for Instances. If the installer prints `no hardware virtualization: VM pods disabled`, VM pods are not available on that Instance; containers and gVisor sandboxes work.

Elastic Metal servers are physical machines. Scaleway's own guide shows KVM running on them, so they can run VM pods. Install Ubuntu or Debian on them, then run the one-line install or paste the setup script into a root shell.

## Backups on Scaleway

Scaleway's S3-compatible Object Storage works as a backup destination. See [Backups](/features/backups).
