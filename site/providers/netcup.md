# netcup

This page covers running Cloudify on netcup VPS and root servers: installing the OS from the Server Control Panel (SCP), adding the server to your cluster, the netcup firewall and VM pods. Read [Choosing a provider](/providers/) first for the general requirements.

Cloudify runs on netcup VPS with Debian 13; this setup is tested on real servers.

## Order a server

Any current VPS or root server with at least 1 GB of RAM works; 2 GB or more is more comfortable. netcup's ARM servers work too (Cloudify supports arm64), as long as the images you want to run are built for arm64.

## Install the operating system

netcup installs the OS from the Server Control Panel (SCP):

1. Log in to the SCP and select your server.
2. Open **Images**. Under the official images, choose Debian (12 or newer) or Ubuntu (22.04 or newer), then **Minimal**.
3. Choose the large partition layout with the OS as root partition (netcup's recommended option), so Cloudify can use the whole disk for pods and volumes.
4. Click **Install** and confirm. This erases the server's disk.

When the installation is finished, the SCP shows the new root password. Log in over SSH as root.

::: warning netcup reboots during installation
netcup reboots the server during image installation. This once cut off a Cloudify install that had started at first boot. The installer has handled this since v0.1.7: it repairs the interrupted package install and waits for other package managers. To be safe, wait until the SCP reports that the installation is finished before you install Cloudify, and prefer the setup script (below), which retries on its own after a reboot.
:::

## Install Cloudify

For your first server, run the [one-line install](/guide/install) as root:

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
```

## Add a netcup server to your cluster

Use a provider setup script so the server joins on its own, even if it reboots on the way:

1. In your Cloudify console, open **Nodes → Add server → Provider setup script** and copy the script, or run `cloudify nodes add --script --name netcup > setup.sh`.
2. Log in to the new netcup server as root and paste the whole script into the shell.

The script installs a small `cloudify-setup` service that starts right away, waits for the network, installs Cloudify and joins. If the server reboots before it is done, the service runs again at the next boot. Follow progress with `tail -f /var/log/cloudify-setup.log`.

netcup's documentation does not describe a field for a custom script or cloud-init user data when installing an image from the SCP. If your SCP offers one, you can paste the setup script there instead.

The one-time join command from **Nodes → Add server → Run a command** works too, but it does not retry after a reboot.

## Firewall

netcup's firewall is configured per server in the SCP under **Firewall**, using policies:

- On newly ordered servers, the firewall allows all traffic at first, except email (SMTP). Cloudify works without changes.
- On older servers, open **Firewall** and click **Configure** to turn it on.
- The firewall is stateful for TCP only. **UDP needs both an incoming (ingress) and an outgoing (egress) rule.**
- As soon as you create your own incoming rule, everything else incoming is dropped.

If you write your own policy, allow:

| Direction | Protocol | Port | Why |
|---|---|---|---|
| Incoming | TCP | 22 | Your SSH access |
| Incoming and outgoing | UDP | 51820 | Mesh links to your other servers |
| Incoming | TCP / UDP | each endpoint port you publish | Game servers and other TCP/UDP endpoints (UDP endpoints need outgoing rules too) |
| Incoming | TCP | 80 and 443 | Only if you use HTTPS without Cloudflare on this server |

Outgoing UDP is also needed for DNS and for STUN (`stun.cloudflare.com:3478`, `stun.l.google.com:19302`), which the mesh uses to find its public address. Websites through Cloudflare Tunnel need no incoming rule.

The default policy blocks SMTP. If a pod has to send email directly over SMTP, remove the **netcup Mail block** policy from the server, or use a mail relay on another port.

## VM pods

netcup VPS do not offer KVM to the server, so VM pods are not available there. The installer prints `no hardware virtualization: VM pods disabled, containers work`. Containers and gVisor sandboxes work normally.

If you need VM pods, run them on another server in your cluster that has hardware virtualization, such as a dedicated server or a machine at home.

## Endpoints

When a server has its public IPv4 on its own network interface, Cloudify publishes TCP and UDP endpoints directly on it, and `cloudify endpoints ls` shows them as `active (direct)`. If an endpoint shows **Needs port forward** instead, see [Troubleshooting](/guide/troubleshooting#an-endpoint-does-not-work).
