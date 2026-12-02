# Cloudify — Design

Date: 2026-12-02 · Status: approved via Q&A, owner delegated remaining calls

## 1. Intent

Cloudify is a self-hosted deployment platform for home servers and small fleets, aimed at
developers and IT people. One command on a fresh Linux server installs it; a short terminal
wizard (Cloudflare token → management domain → subdomain → owner account) ends with a working
web console at e.g. `https://console.mathiassol.dev`.

It must be **powerful but crazy easy**: web console, CLI, and AI agents (Claude etc. driving the
CLI) are all first-class. The north-star scenario:

> "Use the cloudify CLI and create a NeoForge 1.21.1 Minecraft server with these mods, host it at
> mc.mathiassol.dev." — then send a friend a one-time invite link; they get an account with zero
> grants; the owner grants them access to just that pod; they upload mods, edit files and use the
> terminal from the web console.

### Goals
- One-command install, one-command node join (`curl … | sudo bash` with embedded join key).
- Masterless multi-node cluster: every node is equal; unplugging any node loses only the pods on it.
- Pods with selectable isolation: container (runc), sandbox (gVisor), VM (KVM).
- Public endpoints on any Cloudflare zone: HTTP(S) via Cloudflare Tunnel, raw TCP/UDP (games) via DNS.
- Strong auth: no signup, owner-created accounts + one-time invites, TOTP 2FA, passkeys,
  fine-grained grants assignable directly or via roles.
- Secrets at pod / machine / global scope; global replicated cluster-wide.
- Web console with terminal + file manager per pod; soft neutral design.
- CLI that is AI-friendly (`--json`, non-interactive, `exec`, file ops, SSH, built-in agent guide).

### Non-goals (v1)
- Kubernetes compatibility, Helm, multi-tenant billing.
- Cross-node private pod networking (pods talk to other nodes' pods via endpoints only, for now).
- Automatic pod failover (we do snapshots + one-click restore instead — owner's choice).
- Windows/macOS as *server* hosts (the CLI runs everywhere).

### Anti-goals
- A cluttered, colourful "enterprise dashboard" look.
- A setup that needs manual port juggling or config files for the common path.
- Losing cluster control when one node dies (no single "primary").
- Leaking the owner's Cloudflare account: least-privilege API token only.

## 2. Decisions taken in Q&A

| Topic | Decision |
|---|---|
| Public traffic | **Hybrid**: HTTP(S) through Cloudflare Tunnel (all nodes run a connector for the same tunnel → HA ingress); TCP/UDP via DNS-only A/SRV records to the node's public IP with UPnP auto-forward, else clear port-forward instructions. |
| Replication | **Multi-master CRDT**: every node holds full cluster state, accepts writes, syncs peer-to-peer. Per-field last-writer-wins with hybrid logical clocks. Works with 2 nodes. |
| Pod runtime | **Own orchestrator** on containerd (runc / gVisor `runsc`) + full VMs via QEMU/KVM. No Kubernetes. |
| Apps | **Templates + generic pods**. Template catalog (Minecraft Java incl. NeoForge/Fabric/Forge/Paper with mod lists, static site, Node, Python, Postgres, Ubuntu box). |
| Cloudflare credential | **Scoped API Token**: Zone:Zone:Read, Zone:DNS:Edit, Account:Cloudflare Tunnel:Edit, Account:Account Settings:Read. |
| Pod SSH | **Gateway via CLI**: SSH tunnelled over HTTPS/WebSocket through the management domain; no open ports. Same path powers the web terminal. `cloudify ssh-config` enables scp/rsync/VS Code via ProxyCommand. |
| Pod data | **Opt-in scheduled snapshots** copied to peer nodes; one-click/CLI restore onto a surviving node. |

## 3. Architecture

### 3.1 Binaries (Go, one module)
- `cloudifyd` — node daemon (systemd). Subcommands: `run`, `setup` (first-node wizard), `join`,
  `version`. Serves API, console (embedded SPA), ingress, SSH gateway, peer links.
- `cloudify` — CLI for Linux/macOS/Windows (amd64/arm64). Served by every node at
  `https://<console>/dl/cloudify-<os>-<arch>` so the cluster is self-distributing.
- `install.sh` — fresh-server bootstrap. Join script is rendered per token by the cluster.

### 3.2 Module system
`internal/core` defines a `Module` interface (`Name`, `Init(ctx, *Core)`, `Start`, `Stop`,
`Routes(r)`, `Grants() []GrantDef`). Core owns config, store, event bus, cluster, HTTP router.
Modules: `auth` (accounts), `secrets`, `pods`, `network`, `endpoints`, `snapshots`, `templates`,
`hardware`, `console`, `sshgw`. Each module declares the grant actions it introduces so the
permission UI is generated, not hard-coded.

### 3.3 Data store + replication (`internal/store`)
- SQLite (pure-Go driver, WAL) at `/var/lib/cloudify/state.db`.
- **CRDT model**: every replicated record is a document `(collection, id)` stored as per-field
  rows `fields(col, id, field, value, hlc, origin)`; deletion is a `_deleted` field (tombstone).
  Merge rule: higher `(hlc, origin)` wins per field. A materialised `docs(col,id,json)` table
  plus in-memory caches serve queries.
- **HLC**: 48-bit wall-ms + 16-bit logical counter; tie-break on node id.
- **Sync**: each node tracks a version vector `{origin → max hlc seen}`. Peer link exchanges
  vectors on connect, then streams deltas (`rows where origin=N and hlc > vv[N]`) and pushes new
  writes live. Convergence is guaranteed because each field row only ever moves forward.
- **Scopes**: `cluster` collections replicate (users, roles, grants, sessions, PATs, invites,
  nodes, pods metadata, endpoints, global secrets, templates, audit, settings). `local`
  collections never leave the node (machine/pod secrets, runtime state).
- **Uniqueness under partition** (e.g. two nodes create username `alex`): deterministic
  resolution — the earliest HLC keeps the name, the later is suffixed and flagged in audit.

### 3.4 Cluster (`internal/cluster`)
- **Cluster CA** (Ed25519) generated at setup; every node has an mTLS cert. **Cluster master
  key** (32 bytes) encrypts secrets; distributed only over the authenticated join channel.
- **Join**: console/CLI generates a one-time, 1-hour join token →
  `curl -fsSL https://console.example.dev/join/<token> | sudo bash`. Script installs deps,
  downloads binaries from the console, runs `cloudifyd join`. Join exchanges a CSR for a node
  cert, receives CA + master key + peer list + tunnel token, then does a full sync.
- **Peer links**: TLS 1.3 mutual-auth on `:7443` to each peer's advertised addresses (LAN first,
  then public). Endpoints: `/peer/sync` (WebSocket delta stream), `/peer/rpc` (forwarded API
  calls for pods on that node: exec, files, logs, stats), `/peer/proxy` (ingress forwarding),
  `/peer/snapshot`. Heartbeats derive node health locally (no leader election needed).
- Any node can serve any API call; pod-local operations are forwarded to the owning node.

### 3.5 Hardware (`internal/hardware`)
Detects CPU model/cores/threads/flags (vmx/svm → KVM capable), RAM, disks & free space,
filesystem (btrfs/zfs → native snapshots), GPUs (`/sys/bus/pci`), NICs/IPs, public IP, arch,
kernel, cgroup v2, gVisor/QEMU availability. Stored on the node document; refreshed periodically.
Used by the scheduler and shown in the console.

### 3.6 Pods (`internal/pods`)
Pod spec: `name, node (or auto), isolation (container|sandbox|vm), image (OCI ref or OS image for
VMs), cpu, memoryMB, diskGB, env, secrets refs, volumes, ports, command, restart policy,
template ref + params`.
- **container / sandbox**: containerd Go client, namespace `cloudify`; runtime `runc` or
  `runsc` (gVisor shim). Volumes = host dirs under `/var/lib/cloudify/volumes/<pod>/`.
  Resource limits via cgroup v2.
- **vm**: QEMU + KVM (`-machine q35,accel=kvm`), Ubuntu/Debian cloud images, qcow2 overlay disk,
  cloud-init NoCloud seed (hostname, network, gateway SSH key, packages). Tap on the pod bridge.
- **Networking**: bridge `cfy0`, per-node /24 from `10.89.0.0/16` (allocated via cluster
  state), NAT egress via nftables, CNI bridge + host-local IPAM for containers.
- **Scheduler**: explicit node or best fit by free memory/CPU and capability (VM needs KVM).
- **Shell backend** (interface `PodShell`): containers → containerd exec with PTY and file ops on
  the container rootfs (`/proc/<pid>/root`); VMs → SSH/SFTP into the guest with the gateway key.
- Logs (ring files), stats (cgroups / QEMU process), lifecycle events on the event bus.

### 3.7 Network & endpoints (`internal/network`, `internal/cloudflare`)
- Cloudflare client: token verify, accounts, zones, DNS CRUD, remote-managed tunnel CRUD,
  tunnel config, tunnel token.
- One tunnel per cluster. Every node runs `cloudflared tunnel run --token` (supervised child).
  Tunnel ingress is a catch-all → `http://127.0.0.1:7080` (cloudifyd ingress).
- **Ingress proxy** routes by Host: console host → API/UI; endpoint hosts → pod IP:port locally
  or via `/peer/proxy` to the owning node. WebSockets supported.
- **HTTP endpoint** create = proxied CNAME `<host>` → `<tunnel>.cfargotunnel.com` + route record.
- **TCP/UDP endpoint** create = host port listener/DNAT on the pod's node → pod; DNS-only A
  record to node public IP; optional SRV (e.g. `_minecraft._tcp`); UPnP IGD mapping attempt,
  status reported (`forwarded` / `needs manual forward: router → 192.168.1.20:25565`).

### 3.8 Auth — accounts module (`internal/auth`)
- No signup. Owner creates users or one-time **invite links** (single use, expiry; invitee sets
  username + password; starts with zero grants).
- Passwords: argon2id. Login rate limiting + progressive lockout.
- **TOTP 2FA** (RFC 6238) with recovery codes; **mandatory for owner** at first login; owner can
  require it per user or globally. **Passkeys** (WebAuthn) as second factor or passwordless login.
- Sessions: opaque random tokens (hashed in store, replicated so any node accepts them),
  HttpOnly/Secure/SameSite=Strict cookie, CSRF header check.
- **CLI login**: device flow — `cloudify login console.example.dev` shows a code, owner approves
  in the console, CLI receives a personal access token (PAT, hashed at rest, revocable,
  optionally reduced grants, optional expiry).
- **Grants**: `action` + `resource` pairs, e.g. `pods.files.write` on `pod:mc`, or `pods.view`
  on `*`. Actions are declared by modules. **Roles** are named grant sets. Effective permissions
  = direct grants ∪ role grants; owner implicitly has all. Every API handler checks grants.
- Audit log (replicated) of security-relevant actions.

### 3.9 Secrets (`internal/secrets`)
Scopes: `global` (replicated), `machine:<node>` (local to node), `pod:<pod>` (local to pod's
node, included in that pod's snapshots). Values encrypted with XChaCha20-Poly1305 under the
cluster master key. Injected into pods as env vars or files (`/run/cloudify/secrets/<NAME>`).
Values are write-only via API unless the caller has `secrets.reveal`.

### 3.10 Snapshots (`internal/snapshots`)
Opt-in per pod with schedule + retention. Volume snapshot = zstd tar (or btrfs/zfs native when
available) + pod spec + pod-scoped secrets, copied to N peer nodes via `/peer/snapshot`. Restore
onto any node recreates the pod from the latest copy.

### 3.11 Templates (`internal/templates`)
Declarative YAML: params schema (typed, with defaults) + pod spec template + endpoint hints.
Built-ins: `minecraft-java` (itzg/minecraft-server: TYPE=VANILLA/PAPER/FABRIC/FORGE/NEOFORGE,
VERSION, MODRINTH_PROJECTS / CurseForge, memory, EULA), `static-site`, `node-app`,
`python-app`, `postgres`, `ubuntu` (generic box), `ubuntu-vm`. Users can add templates.

### 3.12 API
REST JSON under `/api/v1`, WebSockets for terminal, logs, events. Errors are typed
`{error:{code,message}}`. Machine-readable OpenAPI served at `/api/v1/openapi.json`.

### 3.13 CLI
`cloudify login|logout|whoami`, `pods ls|create|get|start|stop|restart|rm|logs|stats`,
`exec <pod> -- cmd`, `ssh <pod>` (native Go SSH client over WSS; works on Windows),
`ssh-config`, `files ls|cat|put|get|rm|mkdir|edit`, `endpoints ls|add|rm`,
`secrets ls|set|rm`, `templates ls|show`, `deploy <template> --set k=v`,
`nodes ls|join-command`, `users …`, `roles …`, `invites create`, `snapshots …`,
`agent-guide` (prints a concise guide for AI agents). Global `--json`, `--yes`; exit codes
are meaningful. `cloudify mcp` exposes the same operations as an MCP server (stretch).

### 3.14 Console (web)
React + TypeScript + Vite, embedded via `go:embed`. TanStack Query, xterm.js terminal,
CodeMirror file editor, **Iconsax icons, Bulk variant**. Pages: login / 2FA / passkey,
first-run 2FA enrolment, Overview, Pods (list, detail: overview, terminal, files, logs,
endpoints, secrets, snapshots, settings), Deploy (templates), Endpoints, Secrets, Nodes
(hardware, add-server command), Users, Roles, Invites, Audit, Settings, Account (2FA, passkeys,
tokens).

**Design language** — soft, matte, neutral; the lightest colour is the canvas so it reads as
soft white:
- Light: canvas `#f7f7f8` (lightest thing on screen), raised surface `#efeff1`, inset/input
  `#e8e8eb`, hairline `#dedee2`, text `#1b1b20` / muted `#6b6b75`.
- Dark (soft grey, not black): canvas `#202024` (darkest thing on screen), surface `#27272c`,
  inset `#2e2e34`, hairline `#36363d`, text `#e7e7eb` / muted `#9a9aa4`.
- Accent "use with caution" — calm indigo `#5457d6` (dark mode `#8487f0`) for primary/important
  actions and focus only. Danger `#d1453b`, success `#2f9e6b`, warning `#c98a1a`, used sparingly.
- Generous radius (12–16px), soft shadows only for overlays, Inter + JetBrains Mono (bundled).

### 3.15 Install & setup flow
1. `curl -fsSL https://raw.githubusercontent.com/<owner>/cloudify/main/install.sh | sudo bash`
2. Installer: checks OS (Ubuntu 22.04+/Debian 12+, amd64/arm64), installs containerd, runc,
   CNI plugins, nftables, QEMU/KVM + cloud-image tools, gVisor, cloudflared; installs binaries;
   writes systemd unit; launches `cloudifyd setup` on `/dev/tty`.
3. Wizard: hardware summary → asks for Cloudflare API token (prints exact scopes + link) →
   verifies → background prep (CA, keys, store, tunnel, image pre-pull) → pick management zone
   from list → subdomain (default `console`) → owner username + password → creates DNS +
   tunnel route, starts service → prints `https://console.example.dev`.
4. First login forces TOTP enrolment for the owner; passkey enrolment offered.

## 4. Approaches considered
- Networking: tunnel+DNS hybrid (chosen) vs direct-only (exposes IP, needs forwarding for all)
  vs Spectrum (paid).
- Replication: CRDT multi-master (chosen; 2-node HA, LWW conflicts) vs Raft (strict but needs 3).
- Runtime: own orchestrator (chosen; light, full control) vs k3s (heavy, 3-node HA) vs Incus
  (large dependency, Raft clustering).
- Templates + generic (chosen) vs generic only.

## 5. Testing strategy
- Go unit tests per package; property tests for CRDT convergence (random op orders, partitions).
- Multi-node integration tests run several in-process daemons on different ports.
- E2E in WSL Ubuntu 24.04 (KVM available): boot fresh Ubuntu cloud-image VMs with QEMU as
  "fresh servers", run the one-line installer, join a second node, kill a node, verify the
  console stays up and state converges. Cloudflare parts tested against the real API with a
  token from the owner (scopes in §2), plus a fake CF server for CI.

## 6. Calls made by the builder (owner may override)
Go + React/Vite; SQLite pure-Go; QEMU over Cloud Hypervisor (broader image/compat support);
itzg/minecraft-server for Minecraft; ports 7080 (ingress, localhost), 7443 (peer mTLS),
pod subnet 10.89.0.0/16; accent indigo; Inter/JetBrains Mono; Ubuntu/Debian first.
