# Ports and paths

This page lists the network ports Cloudify uses, the files and folders it keeps on each server, the systemd service and where to find logs. Use it to set up a firewall or to find something on a server.

## Ports Cloudify listens on

| Port | Protocol | Listens on | Used for | Open to the internet? |
|---|---|---|---|---|
| 7080 | TCP | `127.0.0.1` by default | The console, the API and HTTP endpoints. The Cloudflare connector on the same server sends traffic here. | No. With a LAN-only install (`cloudifyd setup --listen 0.0.0.0:7080`) it is reachable on your network. |
| 7443 | TCP | all addresses | Connections between servers (mutual TLS with the cluster's own certificates). | No. Servers reach each other over the mesh. |
| 51820 | UDP | all addresses | The WireGuard [mesh](/features/networking#how-servers-reach-each-other) between servers. | Optional. An open port helps servers find a direct path; without it they use the Cloudflare relay. |
| 80, 443 | TCP | all addresses | [HTTPS without Cloudflare](/features/domains-and-endpoints#https-without-cloudflare), only on servers that answer it. Port 80 answers certificate challenges and redirects to HTTPS. | Yes, when you use direct HTTPS. |
| your choice | TCP or UDP | all addresses (IPv4 and IPv6) | [TCP and UDP endpoints](/features/domains-and-endpoints#tcp-and-udp-endpoints), such as `25565` for Minecraft. Opened on the pod's server, or on the gateway server that forwards them. | Yes, for the endpoints you publish. |
| 53 | UDP and TCP | the pod bridge address only | The name service for pods (project names and `<name>.cluster.internal`). | No. Only pods use it. |

Ports 22, 7080 and 7443 cannot be used as public ports of an endpoint. Ports 80 and 443 cannot be used either while HTTPS without Cloudflare is on.

You can change some of these in `/etc/cloudify/cloudifyd.json` (see [below](#the-config-file)): `listen` for port 7080, `peerListen` for 7443 and `meshPort` for 51820.

HTTPS endpoints through Cloudflare Tunnel, SSH and SFTP into pods (`cloudify ssh`), the web terminal and `cloudify forward` need no extra ports. They go through the console address.

### A firewall example

For a server with a public IP that uses Cloudflare Tunnel and hosts a Minecraft server:

| Allow incoming | Why |
|---|---|
| TCP 22 | Your own SSH access to the server |
| UDP 51820 | Direct mesh paths (optional) |
| TCP 25565 | The Minecraft endpoint |
| TCP 80 and 443 | Only if you use HTTPS without Cloudflare |

### Outgoing connections

Servers need to reach the internet for:

- the Cloudflare API and Cloudflare Tunnel (when Cloudflare is connected);
- STUN servers, to learn their public address (`stun.cloudflare.com:3478` and `stun.l.google.com:19302`);
- release checks and downloads from GitHub (Cloudify updates, `cloudflared`, `restic`);
- container image registries;
- your backup destinations, notification channels and Let's Encrypt, when you use them.

## Files and folders

### Programs

| Path | What |
|---|---|
| `/usr/local/bin/cloudifyd` | The server daemon. A link to the current version in `/var/lib/cloudify/versions/`. |
| `/usr/local/bin/cloudify` | The CLI, also a link to the current version. |
| `/usr/local/bin/cloudflared` | The Cloudflare Tunnel connector, installed by the install script. If it is missing, Cloudify downloads it to `/var/lib/cloudify/bin/cloudflared`. |
| `/var/lib/cloudify/bin/restic-<version>` | The backup tool, downloaded on first use and checked against its known checksum. |

The install script also installs containerd, runc, QEMU and nftables from your distribution, and gVisor (`runsc`) when it is available.

### The config file

`/etc/cloudify/cloudifyd.json` holds the settings of this one server. Settings for the whole cluster live in the cluster's replicated state, not here. The file is readable by root only.

| Key | Default | Meaning |
|---|---|---|
| `nodeId`, `nodeName` | set at setup | This server's id and name. |
| `dataDir` | `/var/lib/cloudify` | Where Cloudify keeps its data. |
| `listen` | `127.0.0.1:7080` | The console, API and ingress address. |
| `peerListen` | `:7443` | The address for connections between servers. |
| `meshPort` | `51820` | The mesh UDP port. |
| `meshRelayHost` | | Your own HTTPS hostname to use as this server's mesh relay when Cloudflare is not connected. |
| `updateChannel` | `stable` | `stable` or `beta`. |

Restart the service after you change it: `sudo systemctl restart cloudifyd`.

### The data folder

Everything else lives in `/var/lib/cloudify`:

| Path | What |
|---|---|
| `state.db` | The cluster's replicated state (SQLite): users, pods, endpoints, settings, secrets (sealed). Every server has a full copy. |
| `keys/` | The cluster CA (`ca.crt`, `ca.key`), this server's certificate (`node.crt`, `node.key`), the master key that seals secrets (`master.key`, and `master-<n>.key` for each newer generation after a [key rotation](/reference/security#key-rotation)), the key other servers use to send this one a new master key (`box.key`), the WireGuard key (`wg.key`) and other keys. |
| `pods/<pod>/` | Each pod's files on this server: `volumes/<volume>/` for its volumes, and `vm/` with the disk of a VM pod. |
| `images/` | OS images for VM pods. |
| `snapshots/` | Snapshot archives, of this server's pods and copies of other servers' pods. |
| `replication/` | Copies of other servers' pods kept by [replication](/features/high-availability#continuous-replication-and-failover). |
| `backup/` | Working space for backups (dumps are staged here before upload). |
| `logs/` | Stored pod logs, one file per day, compressed after the day ends. |
| `metrics.db` | Metrics history of this server and its pods. |
| `builds/` | Build logs and working files for [Git deploys](/features/git-deploys). |
| `acme/` | Certificates for HTTPS without Cloudflare. |
| `versions/` | Installed Cloudify versions. The previous one is kept for instant rollback. |
| `update/` | The state of an update in progress. |

::: warning
`keys/` holds the cluster's keys. Anyone with it can join the cluster and read its secrets. Do not copy it off the server; use a [recovery file](/features/recovery) instead.
:::

Pods run in containerd under the namespace `cloudify`. Pod network namespaces are in `/var/run/netns`.

## The systemd service

Cloudify runs as one service, `cloudifyd`:

```sh
sudo systemctl status cloudifyd
sudo systemctl restart cloudifyd
```

The unit file is `/etc/systemd/system/cloudifyd.service`. It runs `/usr/local/bin/cloudifyd run`, starts after containerd and restarts on its own if it stops. The Cloudflare connector runs as a child of `cloudifyd`, so it has no service of its own.

Servers added with a provider setup script also get `cloudify-setup.service`, which installs Cloudify on first boot.

## Logs

| What | Where |
|---|---|
| Cloudify itself | `journalctl -u cloudifyd -f` |
| The install script | `/var/log/cloudify-install.log` |
| First-boot setup from a provider setup script | `/var/log/cloudify-setup.log` (or `journalctl -u cloudify-setup`) |
| A pod's output | `cloudify logs <pod>`, or the pod's **Logs** tab. See [Health and monitoring](/features/health-and-monitoring#logs). |
