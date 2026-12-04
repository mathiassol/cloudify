# Cloudify

A self-hosted deployment platform for your own servers. One command installs it on a
fresh Linux box; a short wizard connects your Cloudflare account; a minute later your
console is live at `https://console.yourdomain.dev`. Add more servers with one line —
they become **equal peers**: unplug any server and the rest keep running.

- **Pods** with the isolation you choose: containers (runc), sandboxes (gVisor) or full
  KVM virtual machines — each with a terminal, file manager, logs, SSH and SFTP.
- **Public endpoints** on any of your Cloudflare domains: HTTPS through Cloudflare Tunnel
  (no port forwarding), raw TCP/UDP for game servers: direct on servers with a public IP,
  UPnP on home routers, or routed through another server of the cluster that has a public
  IP. Dynamic DNS for home IPs, a DNS page that shows which records Cloudify owns and
  cleans up leftovers, and `cloudify forward` for private access to any pod port.
- **App catalog**: Minecraft Java (Vanilla/Paper/Fabric/Forge/NeoForge/Quilt/Purpur with
  Modrinth mods), static sites, Node.js and Python apps from git, PostgreSQL, Redis,
  Ubuntu dev boxes and VMs — or any image.
- **Strong accounts**: no signup — the owner creates users or one-time invite links;
  TOTP and passkeys; permissions are grants (`pods.files.write` on `pod:mc`) given
  directly or through roles.
- **Masterless cluster**: every node holds the full state in a CRDT-replicated store;
  secrets are encrypted with a cluster key; global secrets sync everywhere.
- **Snapshots** of pod data, copied to other servers, restorable onto any survivor.
- **CLI built for humans and AI agents** (`--json` everywhere, `cloudify agent-guide`).

## Install

On a fresh Ubuntu 22.04+/Debian 12+ server (amd64 or arm64):

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
```

That one command checks the server, installs everything, verifies the release signature and
checksums, and starts the setup wizard:

1. **Reachability** — your own domain over HTTPS through Cloudflare (recommended, no open
   ports) or local network only.
2. **Cloudflare token** — the wizard prints a link that opens Cloudflare's token form
   pre-filled, then checks the token and tells you exactly which permission is missing, if any:

   | Scope   | Permission        | Access |
   |---------|-------------------|--------|
   | Zone    | Zone              | Read   |
   | Zone    | DNS               | Edit   |
   | Account | Cloudflare Tunnel | Edit   |

3. **Domain and subdomain** for the console (warns before replacing an existing record).
4. **Owner account**, a review screen, then setup runs and waits until the console is online.

Open the console, sign in, and set up two-factor authentication (required for the owner).
Pin a version with `…/releases/download/v0.1.1/install.sh`. Re-running the command on an
installed server tells you how to update instead of reinstalling.

Unattended / LAN-only install:

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo CLOUDIFY_NO_SETUP=1 bash
sudo cloudifyd setup --owner admin:'a long password' --cf-token "$TOKEN" --domain example.dev --subdomain console
# or without Cloudflare, reachable on the LAN:
sudo cloudifyd setup --owner admin:'a long password' --listen 0.0.0.0:7080
```

### Add a server

Console → **Nodes → Add server**, or `cloudify nodes add`, gives a single-use command:

```sh
curl -fsSL https://console.example.dev/join/cfy_join_… | sudo bash
```

The new server receives the cluster keys end-to-end encrypted (pinned to the cluster CA)
and starts replicating immediately. Servers do not need to share a network: see below.

### Servers from a hosting provider (setup script)

Many providers run a script while installing a server ("custom script", "post-install
script", cloud-init "user data"). Console → **Nodes → Add server → Provider setup script**
(or `cloudify nodes add --script`) gives a short script to paste there: every server
ordered with it installs Cloudify and joins on its first boot, whether the provider runs
the script inside its installer or after booting. Scripts are reusable (choose how many
servers and for how long), revocable, and can require your approval for each server
(`cloudify nodes pending` / `approve`). Progress on a new server:
`/var/log/cloudify-setup.log`.

### Servers in different places

Servers find each other over a built-in WireGuard mesh (`cfymesh`, 10.88.0.0/16, UDP 51820),
so a server at home and one at a friend's place or in a VPS form one cluster without
Tailscale or port forwarding:

1. **Direct LAN** when servers share a network.
2. **Direct over the internet**: each server learns its public address with STUN and both
   sides punch through their NATs (and ask the router for a UPnP port mapping).
3. **Cloudflare relay** when no direct path works (strict/CGNAT): every server gets its own
   small tunnel (`cfy-<node>.<your-domain>`) and the already-encrypted WireGuard packets ride
   a WebSocket through it. Without Cloudflare you can point `meshRelayHost` in
   `/etc/cloudify/cloudifyd.json` at your own HTTPS reverse proxy instead.

The mesh switches paths automatically and upgrades back to direct when it can.
`cloudify nodes ls` (LINK column) and the console's Nodes page show the current path and
latency; `GET /api/v1/mesh` has the details. Pods cannot reach the mesh.

## Notifications

Settings → Notifications (or `cloudify notify add`) sends alerts to Discord, Slack, Telegram,
ntfy, webhooks or email: pods that crash or keep crashing, pods that cannot start, servers
that go offline, disks running full, failed backups, Cloudify updates and unknown SSH keys,
plus "back to normal" messages. Each alert is sent once, by the server that saw it, and the
console keeps a 30-day history with delivery results. Choose per channel which categories
and how important (everything, warnings and up, critical only).

## CLI

Download the CLI for your OS from `https://console.example.dev/dl/cloudify-<os>-<arch>`
(`linux|darwin|windows`, `amd64|arm64`), then:

```sh
cloudify login https://console.example.dev          # approve in the browser
cloudify deploy minecraft-java --name mc \
  --set type=NEOFORGE --set version=1.21.1 --set memory=6G \
  --set modrinth=create,jei,sodium \
  --endpoint mc.example.dev:tcp:25565 --wait
cloudify exec mc -- rcon-cli list
cloudify cp ./mods/extra.jar mc:/data/mods/
cloudify ssh mc
cloudify endpoints check mc.example.dev          # test it like a player would
cloudify forward mc 25565                        # or play privately via localhost:25565
cloudify invites create --note "Alex" --grant 'pods.*@pod:mc'   # one-time link for a friend
```

Everything the console can do, the CLI can do. `cloudify agent-guide` prints a compact
operating guide for AI agents (Claude Code, etc.).


## Updates

Cloudify updates itself. The console shows new releases (Settings → Updates) with their priority,
whether they fix a security issue, and **exactly what downtime to expect** on your setup; the CLI
does the same:

```sh
cloudify system status          # versions per server, available updates, expected downtime
cloudify system update          # latest release, servers one at a time
cloudify system update 0.1.0    # any version, including downgrades
cloudify system rollback        # instant: the previous version is kept on standby
cloudify self-update            # the CLI itself, matched to your cluster
```

Every release is signed; each server self-tests the new binary, switches, and must pass health
checks (pods running, endpoints reachable, tunnel and peers connected) or it rolls back on its
own. Pods, the Cloudflare connector and game-server ports keep running during updates; clusters
with two or more servers have no console downtime at all. See [docs/RELEASING.md](docs/RELEASING.md).

## Architecture

- `cloudifyd` — the node daemon: API, embedded console, ingress proxy, SSH gateway,
  peer links (mTLS on :7443), pod orchestration on containerd / gVisor / QEMU-KVM.
- `cloudify` — the CLI.
- State: SQLite per node; every top-level field is a last-writer-wins register ordered
  by hybrid logical clocks, replicated peer-to-peer with version-vector deltas.
- Public HTTP: one Cloudflare Tunnel per cluster, every node runs a connector (HA).
- Node-to-node: userspace WireGuard (wireguard-go) with a custom bind that multiplexes
  WireGuard, STUN and authenticated disco probes on one UDP socket and falls back to a
  per-node Cloudflare tunnel relay; peer links prefer the mesh address.

See `docs/superpowers/specs/2026-12-02-cloudify-design.md` for the full design.

## Roadmap

What comes next and why: [docs/ROADMAP.md](docs/ROADMAP.md).

## Development

```sh
cd web && npm ci && npm run build && cd ..   # console → internal/console/dist
go test ./...
go run ./cmd/cloudifyd run --dev --data ./devdata --seed-owner admin:supersecret123 --dev-token-file ./devdata/token
```

Pods need Linux (containerd, runc, gVisor, QEMU); `test/smoke` and `test/e2e/vm-e2e.sh`
exercise real pods and a two-server cluster built from fresh Ubuntu VMs.
