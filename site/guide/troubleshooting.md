# Troubleshooting

This page lists where Cloudify writes its logs, the install failures the installer reports and how to fix them, and what to check when a server shows offline, an endpoint does not work or a pod will not start.

## Where the logs are

On each server:

| What | Where |
|---|---|
| The Cloudify daemon | `journalctl -u cloudifyd` (add `-f` to follow, `--since "1 hour ago"` to limit) |
| The installer | `/var/log/cloudify-install.log` |
| A provider setup script | `/var/log/cloudify-setup.log` and `journalctl -u cloudify-setup` |
| The Cloudflare Tunnel connector | `journalctl -u cloudify-tunnel` |
| This server's mesh relay tunnel | `journalctl -u cloudify-node-tunnel` |

A pod's own output is in its **Logs** tab, or `cloudify logs <pod>`.

Check that the daemon runs:

```sh
systemctl status cloudifyd
cloudifyd version
```

## Install failures

When the installer stops, it prints `Cloudify install failed:` with a reason, followed by the last lines of `/var/log/cloudify-install.log`.

| Message | What to do |
|---|---|
| `run as root` | Run the command with `sudo`, as shown: `curl … \| sudo bash`. |
| `systemd is required (containers without systemd are not supported)` | Install on a VM or a physical machine, not in an LXC or Docker container. |
| `Ubuntu 22.04 or newer is required`, `Debian 12 or newer is required`, `Cloudify supports Ubuntu 22.04+ and Debian 12+` | Reinstall the server with a supported OS. |
| `unsupported CPU architecture` | Only amd64 and arm64 are supported. On a Raspberry Pi, install a 64-bit OS. |
| `at least 1 GB of RAM is required` | Use a server with more memory. |
| `at least 3 GB of free disk space is needed in /var/lib/cloudify` | Free up space, or mount a bigger disk at `/var/lib/cloudify`. |
| `the package manager is in a broken state` | Run `dpkg --configure -a && apt-get -f install` as root, then run the installer again. |
| `apt-get update failed`, `installing packages failed` | Usually a mirror or network problem. Check the log for the failing package or mirror, check that the server can reach the internet, then try again. |
| `cannot reach GitHub`, `could not download cloudifyd` | The server cannot download the release. Check its DNS and outbound HTTPS access to `github.com`. |
| `could not download the signed release manifest` | Same as above: the release files could not be downloaded. |
| `release signature is invalid: refusing to install`, `checksum of … does not match the signed release` | The download was corrupted or changed on the way. Try again. If it keeps happening, something between you and GitHub is altering downloads; do not work around it. |
| `the downloaded cloudifyd does not run on this machine` | The binary does not match this system. Check `uname -m` and open an issue with the output. |
| `could not start containerd` | Look at `journalctl -u containerd` for the reason. |
| `another Cloudify install is already running` | A setup script is probably installing. Follow it with `tail -f /var/log/cloudify-setup.log`. The installer waits for it. |
| `join failed` | See the lines above it. A join command that was already used or is older than an hour is refused: create a new one on the **Nodes** page. |

Warnings that do not stop the install:

- `gVisor unavailable: sandboxed pods disabled`: containers and VMs still work. Run the installer again later with `CLOUDIFY_FORCE=1` to retry.
- `cloudflared download failed`: Cloudify downloads it again later.
- `no hardware virtualization: VM pods disabled`: the server does not expose KVM. See [Providers](/providers/).

### Setup wizard problems

- **The token is rejected or misses a permission.** The wizard says which permission is missing. Edit the token in the Cloudflare dashboard, or create a new one with the link the wizard prints. See [Install](/guide/install).
- **"containerd is not running"**: run `sudo systemctl start containerd`, then `sudo cloudifyd setup` again.
- **"Not confirmed from this server yet"** after setup: the console usually works in your browser already. New DNS names can take a few minutes to reach every resolver. Cloudify keeps the tunnel running.
- **"is empty: setup was interrupted"** in `journalctl -u cloudifyd`: the server crashed or rebooted during setup. Run `sudo cloudifyd setup`, or the join command, again.

## A server shows offline

The **Nodes** page marks a server offline when the server you are looking from has no live link to it.

1. **Is the server running?** Check it in your provider's panel, or log in and run `systemctl status cloudifyd`.
2. **Is Cloudify running on it?** If not, start it with `sudo systemctl start cloudifyd` and read `journalctl -u cloudifyd -n 100` for the reason it stopped.
3. **Can the servers reach each other?** Look at the mesh path on the **Nodes** page. Servers connect directly over UDP 51820 when they can, and through a Cloudflare relay when they cannot. If a server behind a strict firewall stays offline, allow outbound UDP, or allow inbound UDP 51820 on the servers with a public IP. See [Networking](/features/networking).
4. **Is its disk full?** `df -h /var/lib/cloudify` tells you.

While a server is offline, the others keep running. Its pods stop being reachable unless they have copies on other servers. See [High availability](/features/high-availability).

## An endpoint does not work

Start with what Cloudify knows:

```sh
cloudify endpoints ls
cloudify endpoints check web.example.dev
```

`endpoints ls` shows each endpoint's state: **Active**, **Setting up**, **Error** or **Needs port forward**, with a message. `endpoints check` tests the endpoint from your computer: whether the name resolves, and whether the address answers.

Common causes:

- **The DNS name does not resolve yet.** New records usually appear within a minute. Your computer may still remember an old answer for a few minutes. `cloudify dns ls example.dev` shows the zone's records and who owns them.
- **The app listens on the wrong port or address.** The endpoint's pod port must be the port the app listens on inside the pod, and the app must listen on all addresses (`0.0.0.0`), not only `127.0.0.1`. Test it privately with `cloudify forward web 8080:80` and open `http://localhost:8080`.
- **Needs port forward** (TCP and UDP): the pod's server cannot accept connections from the internet. Your router refused a UPnP mapping, and no other server in the cluster has a public IP to act as a gateway. The message tells you which port to forward on your router to which address. See [Home servers](/providers/home-servers).
- **A provider firewall blocks the port** (TCP and UDP on a server with a public IP). Open the endpoint's public port in your provider's firewall or security group. See [Providers](/providers/).
- **HTTP endpoints and the tunnel**: if no website endpoint works, check `journalctl -u cloudify-tunnel` on your servers, and that Cloudflare is still connected in **Settings → General**.

## A pod will not start

The pod's page explains what went wrong, for example **This pod could not start** with the reason. With the CLI:

```sh
cloudify pods get web
cloudify logs web
```

Common causes:

- **The image cannot be pulled.** Check the image name and tag. For a private image, add a login under **Settings → Registries** (see [Registries](/features/registries)).
- **The image does not support the server's CPU.** An image built only for amd64 does not run on an arm64 server, such as a Raspberry Pi. Pick a multi-architecture image, or place the pod on an amd64 server with a [label](/guide/add-servers#labels-and-placement).
- **The server cannot run this kind of pod.** VM pods need KVM, sandbox pods need gVisor. The **Nodes** page shows what each server supports.
- **Not enough memory.** Check the server's free memory on the **Nodes** page, and the pod's memory limit.
- **The app exits right away.** Read its logs. A missing environment variable or a wrong command are common.
- **It keeps restarting.** A failing [health check](/features/health-and-monitoring) restarts the pod. Check the health check's port and path with `cloudify pods health web`.

## Sandbox pods fail to start

If sandbox (gVisor) pods fail with `unsupported shim version (3)` or `failed to start shim`, or the Nodes page says sandboxes are off because "the installed gVisor needs containerd 2", the server has a gVisor release that is too new for its containerd. gVisor releases from 2026-10-05 on need containerd 2. Debian 13 ships containerd 1.7, which works with gVisor 20260928; Debian 12 ships containerd 1.6, which no current gVisor works with, so sandbox pods are not available there. Ubuntu 22.04 and 24.04 ship containerd 2 and are not affected. Servers installed since Cloudify 0.1.28 get the right release automatically. On an older server, switch to the last compatible release:

```sh
sudo sed -i 's#/releases release main#/releases 20260928 main#' /etc/apt/sources.list.d/gvisor.list
sudo apt-get update && sudo apt-get install -y --allow-downgrades runsc=20260928.0
sudo systemctl restart cloudifyd
```

## Getting help

If you are stuck, open an issue at [github.com/mathiassol/cloudify/issues](https://github.com/mathiassol/cloudify/issues). Include:

- the Cloudify version (`cloudify system status`, or `cloudifyd version` on the server),
- the server's OS and architecture (`cat /etc/os-release`, `uname -m`) and its provider,
- what you did, what you expected and what happened,
- the relevant log lines, for example `journalctl -u cloudifyd --since "1 hour ago"` or the end of `/var/log/cloudify-install.log`.

::: warning
Remove tokens, passwords and secret values from logs before you post them.
:::
