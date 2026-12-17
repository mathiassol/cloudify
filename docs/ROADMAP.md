# Cloudify roadmap

Goal: the deployment system people turn to for their own servers. It should be as easy as
a hosted platform, keep data as safe as a backup appliance, and be painless to move to.

This roadmap covers the features people expect from established tools (Coolify, Dokploy,
CapRover, Portainer, Proxmox, Pelican/Pterodactyl, Unraid) that Cloudify does not have
yet. Debatable ideas are left out on purpose.

## Principles

1. **Simple by default, more when you want it.** Every bigger feature is an opt-in module.
   A fresh install shows pods, endpoints and nodes; backups, Git deploys, replicas,
   failover and SSO stay out of the way until turned on (Settings → Features), and the
   console hides what is off.
2. **One feature, every interface.** Console, CLI (`--json`) and API ship together, plus
   documentation and an end-to-end test on real VMs (two servers or more).
3. **Safe changes.** Anything that can lose data asks first, shows what will happen and can
   be undone (snapshots before risky actions, rollbacks, dry runs).
4. **Masterless stays true.** Every feature keeps working when any one server is gone.

Effort: **S** about 1–3 days · **M** about a week · **L** two weeks or more.

---

## Phase 1: Never lose data, always know what's going on

Why first: a single server today has no off-site backup, and nobody is told when something
breaks. This is what people trust a platform with.

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 1.1 | **Off-site backups** | Backup destinations: S3-compatible (AWS, Backblaze B2, Cloudflare R2, MinIO, Wasabi), SFTP (e.g. Hetzner Storage Box), local disk or another server. Per-pod schedules and retention, encrypted before upload, incremental and deduplicated. | L |
| 1.2 | **Database-aware backups** | Consistent dumps for PostgreSQL, MySQL/MariaDB, Redis and MongoDB pods (templates mark their data), and point-in-time restore where the database supports it. | M |
| 1.3 | **Restore anywhere, verify restores** | Restore a backup onto any server or into a new pod. Optional scheduled test restores that report "restore verified". | M |
| 1.4 | **Cluster disaster recovery** | An encrypted export of cluster state and keys, so a cluster can be rebuilt even if every server is lost. | S |
| 1.5 | **Notifications** | Email, Discord, Slack, Telegram, ntfy and webhooks. Events: pod crashed or restarting in a loop, server offline, disk nearly full, backup failed, endpoint unreachable, update available, applied or rolled back, new SSH key or login. Per-user choice of events, plus quiet hours. | M |
| 1.6 | **Metrics history** | CPU, memory, disk and network per server and per pod for 24 hours, 7 days and 30 days, kept on each server with downsampling and charted in the console. | M |
| 1.7 | **Health checks and self-healing** | HTTP, TCP or command checks per pod, restart when unhealthy, and an "unhealthy" state in the console. | S |
| 1.8 | **Log search and retention** | Searchable recent logs per pod, kept for a set time, downloadable. | M |

Done when: a pod's data survives losing its server and disk, and you get a Discord message
before a full disk takes it down.

Progress: Phase 1 shipped in 0.1.8 to 0.1.15:
- notifications (0.1.8), including endpoint monitoring, quiet hours and SSH login alerts (0.1.13);
- off-site backups with database dumps and restore anywhere (0.1.10);
- health checks (0.1.12);
- cluster disaster recovery (0.1.13);
- metrics history (0.1.14);
- log search (0.1.15).

Moved out of Phase 1, each placed where it fits better:
- Point-in-time database restore → 4.7.
- Templates marking their data volumes → 2.3.
- Per-user notification preferences → 6.5.
- Outside-in checks for TCP endpoints behind a home router → 5.6.
- Per-pod network history → 4.6.
- Logs and history following a moved pod → 4.1.

## Phase 2: Run anything in minutes (adoption)

Why: most self-hosted apps ship as a Docker Compose file, and people pick a platform by its
app catalog.

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 2.1 | **Docker Compose import** | Paste or upload a compose file, or point at a Git repo. Services become pods; volumes, environment, healthchecks and depends_on carry over; ports become suggested endpoints. Updating the file updates the stack. | L |
| 2.2 | **Projects and environments** | Group pods into a project (shared variables and secrets, start, stop and back up together) with environments such as production and staging. | M |
| 2.3 | **Big app catalog** | Hundreds of one-click apps built on compose import. Categories, search, and community catalogs added by Git URL. Every app shows the resources it needs. Apps declare which volume holds their data, their health check and their backup hooks (from 1.2), instead of Cloudify guessing from the image name. | M, ongoing |
| 2.4 | **Private registries** | Credentials for GHCR, Docker Hub, GitLab and self-hosted registries. | S |
| 2.5 | **Image updates** | "New image available" per pod. Opt-in automatic updates that snapshot first and roll back if health checks fail. | M |
| 2.6 | **Scheduled tasks** | Cron-style jobs per pod: run a command, restart, back up (game servers use this too). | S |
| 2.7 | **Advanced container options** (opt-in per pod, from 2.1) | What compose import reports as unsupported today: extra capabilities, devices and GPU passthrough (Plex, Jellyfin, Home Assistant), privileged mode, host networking, sysctls, ulimits, `extra_hosts`, read-only root filesystem, `init`. Admin-only, clearly marked as weakening isolation. | M |

Done when: a Nextcloud, Immich or Gitea compose file from their docs runs with no edits.

Progress:
- Compose import (2.1) and projects with environments (2.2) shipped in 0.1.16, along with private networks between pods (5.4, for containers).
- The Gitea and Nextcloud compose files from their docs run unchanged on two servers (`test/e2e/compose-e2e.sh`).
- Immich's file converts unchanged (unit test). It needs `UPLOAD_LOCATION` and `DB_DATA_LOCATION` answered at deploy time, as its docs say.
- Private registries (2.4) and scheduled tasks (2.6) shipped in 0.1.17.
  - Registry logins are encrypted, shared by every server, and checked against an image before saving. A self-hosted registry on a private network can use plain HTTP.
  - Tasks run a command, restart, start, stop, snapshot or backup on a cron schedule, on the server that runs the pod. They keep a history and alert on failure.
- Image updates (2.5) shipped in 0.1.18.
  - Each server checks its pods' images every 6 hours, using the registry logins.
  - A pod can update by hand or automatically within a time window.
  - Every update snapshots first and keeps the previous image. A pod that does not come back running and healthy is rolled back with its data, and people are notified.
- Advanced container options (2.7) shipped in 0.1.19.
  - Capabilities, devices, NVIDIA GPUs, host network, privileged mode, sysctls, ulimits, extra hosts, read-only root and init.
  - They are behind a new permission, and compose import maps them.
  - NVIDIA GPU pass-through is built on containerd's NVIDIA support but still needs a test on a server with an NVIDIA GPU. The lab has none; do this when one is available.
  - Not covered: `security_opt`, host PID/IPC namespaces and sharing another service's network namespace. Compose import says so. Add them when an app in the catalog (2.3) needs them.
- The app catalog (2.3) shipped in 0.1.20, completing Phase 2.
  - 23 built-in apps, each a compose file plus metadata: category, needs, variables with generated secrets, notes.
  - Apps declare their health (`cloudify.health` label) and how they are backed up (`cloudify.backup.kind/skip/pre/post` labels), instead of Cloudify guessing from image names. Any compose file can use the same labels.
  - Community catalogs come from a Git URL (`apps/<id>/app.yaml`) and are fetched again daily.
  - Verified on lab servers (test/e2e/catalog-e2e.sh): every built-in app except Immich deploys and turns healthy. Immich needs about 6 GB of memory, more than the lab VMs have; verify it on a bigger server.
  - Still ongoing, as planned ("M, ongoing"): growing the built-in catalog toward hundreds of apps (adding ones that are verified to run), and app icons as images instead of emoji.

Placed elsewhere, each where it fits better:
- Compose from a Git repo, and services that use `build:` → 3.1.
- `scale`/`replicas` → 4.5.
- Capabilities, devices, GPUs, privileged and host networking → 2.7.
- Copying an environment together with its data → 4.1.
- Project-scoped secrets → 6.2.
- Name service for VM pods in a project → 5.4.
- Bind mounts of host folders: compose import turns them into empty volumes and says so. A repo-based stack fills them from the repo's files (3.1).

## Phase 3: Ship your own code (developer workflow)

Why: this is the headline feature of Coolify, Dokploy, Railway and Render.

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 3.1 | **Git deploys** | Connect GitHub (app), GitLab, Gitea or Forgejo, or any repo with a deploy key. Builds from a Dockerfile, or detects the language (Nixpacks/buildpacks) when there isn't one. Live build logs, build cache, and a list of past deploys. Also compose stacks straight from a repo (with its config files) and compose services that use `build:` (from 2.1). | L |
| 3.2 | **Push to deploy** | Webhooks deploy on push to a branch, with commit status reported back to the Git host. | S |
| 3.3 | **Zero-downtime deploys** | Start the new version, wait for its health check, switch traffic, then stop the old one. One-click rollback to any earlier deploy. | M |
| 3.4 | **Preview environments** (opt-in) | Each pull request gets its own temporary app on its own subdomain, removed when the PR closes. | M |
| 3.5 | **Built-in registry** | Built images are stored in the cluster and replicated, so any server can run them. | M |
| 3.6 | **Git host accounts** (from 3.1–3.4) | Connect a GitHub (GitHub App), GitLab or Gitea/Forgejo account once and pick repositories from a list instead of pasting URLs and tokens. Webhooks and logins are set up automatically, and the preview's address is posted on the pull request. Pull requests from forks can be deployed after someone approves them. Still open: OAuth sign-in for GitLab/Gitea/Forgejo (today an access token), and checks against real GitHub and GitLab accounts. | M |

Done when: `git push` turns into a live, health-checked HTTPS deploy without opening the console.

Progress:
- 3.1–3.5 shipped in 0.1.21 (`cloudify repos`, a Git page in the console).
  - Builds use BuildKit (Dockerfile, a compose file's `build:`, or Railpack when there is no Dockerfile), with a build cache per server.
  - Images live in the cluster and are copied to every server, with no registry needed.
  - Push webhooks work from GitHub, GitLab, Gitea and Forgejo, and commit statuses are reported back.
  - Single-image apps deploy without downtime and roll back to any of the last five builds.
  - Each pull request gets its own environment.
- Verified on lab servers with public repositories (`test/e2e/repos-e2e.sh`): no failed request during a deploy or a rollback.
- 3.6 built (not released yet; `cloudify repos accounts`, an Accounts panel on the Git page):
  - GitHub: Cloudify creates its own private GitHub App with the manifest flow (a personal account or an organization; GitHub Enterprise Server by its address). Repository lists, clones, statuses and comments use short-lived installation tokens. One app webhook reaches the cluster and is routed by repository. Without a public console address the app's webhook stays off and the console says pushes need one.
  - GitLab, Gitea and Forgejo: an access token, checked when added. Cloudify creates each repository's webhook through the API with a fresh secret and deletes it when the repository is disconnected.
  - A preview that goes live posts its address on the pull request and updates that comment on later pushes (all four hosts).
  - Pull requests from forks wait in `awaiting-approval`; approving (`cloudify repos approve`, or Approve in the console) builds exactly that commit from the pull request's ref. A new push needs a new approval.
  - Account credentials are sealed and re-sealed on key rotation. Connecting an account, and fork approvals, wait until every server runs this version (until then fork pull requests are ignored as before).
  - Calls to Git hosts never reach this machine, link-local or metadata addresses, or the cluster's own ports (checked at dial time); plain http only to private LAN addresses.
  - Unit tests against fake GitHub, GitLab and Forgejo APIs. `test/e2e/gitaccounts-e2e.sh` (a real Forgejo in a pod: account, picked repository, webhook, push, preview comment, fork approval) is written but not run yet.
- Still open for 3.6:
  - OAuth sign-in for GitLab, Gitea and Forgejo accounts (today an access token is pasted once). It needs an OAuth app registered on each host.
  - Checks against real GitHub and GitLab accounts (on hold until the owner sets them up), and a lab run of `test/e2e/gitaccounts-e2e.sh`.
  - Replayed webhook deliveries (the same delivery id) are ignored for an hour, but only by the server that received the first one; a replay that reaches another server within the hour still acts.
  - A GitHub App created while the console had no public address keeps its webhook off. After setting an address, connect GitHub again: Cloudify does not yet switch the existing app's webhook on by itself.

Placed elsewhere:
- Zero-downtime deploys for compose stacks and for apps with volumes → 4.5 (they restart in place today).
- Connecting accounts, automatic webhook setup, preview links on pull requests and approved fork previews → 3.6 (built; see above).

## Phase 4: Survive server loss (the multi-server advantage)

Why: being masterless is our edge, and it should keep apps running too, not just the
control plane. These need two or more servers, which we now have.

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 4.1 | **Move a pod** | One click moves a pod and its data to another server (snapshot, then restore, then switch). Its stored logs and usage history move with it (from 1.6/1.8: today they stay on the old server). The same machinery copies a project environment *with its data* (from 2.2: today a copied environment starts with empty data). | S |
| 4.2 | **Drain a server** | Before maintenance, move every pod off a server, with the downtime estimate shown first. | S |
| 4.3 | **Continuous volume replication** (opt-in per pod) | Incremental copies to a peer every few minutes, so at most minutes of data are lost. | L |
| 4.4 | **Automatic failover** (opt-in per pod) | When a server is gone, its stateless pods restart elsewhere and stateful pods restore their latest replica. Split-brain protection: with two servers a third witness (e.g. Cloudflare reachability) confirms the outage before acting. | L |
| 4.5 | **Replicas and load balancing** | Run N copies of an HTTP app across servers. The tunnel and ingress route only to healthy ones. Compose `scale`/`replicas` map to it (from 2.1: today one copy runs). Rolling, zero-downtime deploys for compose stacks and apps with volumes build on it (from 3.3: today those restart in place). | M |
| 4.6 | **Resource limits and placement** | CPU, memory and disk limits per pod, quotas per user or project, and placement rules (pin, spread, labels). Per-pod network traffic and disk use in the usage history (from 1.6: today only CPU and memory per pod). | M |
| 4.7 | **Point-in-time database restore** (opt-in, from 1.2) | Continuous WAL (PostgreSQL) and binlog (MySQL/MariaDB) archiving to the backup destination, so a database can be restored to any minute, not only to the last dump. | M |

Done when: you pull the plug on one server and a replicated app is back on the other within
a minute, with no manual steps.

Progress (lab-verified; the real cluster's second server is left alone while another agent works on it):
- 4.1 and 4.2 (`cloudify pods move`, `cloudify nodes drain`, Move and "Move all pods away" in the console):
  - A move stops the pod, copies its volumes, logs and metrics history, and starts it on the other server. Pods sharing a volume move together; a stopped pod stays stopped. If anything fails before the switch, the pod starts again where it was.
  - A dry run shows the data size first.
  - `cloudify projects env add … --with-data` copies an environment with its data.
  - Verified by `test/e2e/move-e2e.sh`: Postgres rows, logs and metrics survive a move, the old server drops its copy, and a drained server ends empty and cordoned.
- 4.3 and 4.4 (`cloudify replication`, and a "Copy on another server" panel in a pod's Snapshots tab):
  - Changed 1 MiB chunks are copied every few minutes. The pod pauses for milliseconds at the end of each copy, so the copy is consistent. The copy's server pre-pulls the image.
  - With failover on, a pod with volumes starts from its copy when its server is gone, and a pod without volumes starts elsewhere.
  - A majority of servers (or Cloudflare, with two servers) must agree the server is gone, and a cut-off server stops its failover pods first.
  - Verified by `test/e2e/failover-e2e.sh` on three servers:
    - Postgres is back with every row 46–51 s after its server is switched off.
    - Copying resumes to the third server.
    - A cut-off server fences in 17 s, before the 30 s takeover.
- 4.5 (`--replicas`, and Copies in a pod's settings):
  - Copies are spread over servers and endpoints balance over the healthy ones. Changes roll one copy at a time, and copies on a lost server start elsewhere.
  - Compose `deploy.replicas` and `scale` map to copies.
  - Compose services without volumes update without downtime: a temporary copy serves while they restart.
  - Verified by `test/e2e/replicas-e2e.sh`.
- 4.6: pods can require server labels (`--needs-label`, `cloudify nodes label`), be pinned (drain and failover leave them alone) or join a spread group.
  - Quotas per user or project (`cloudify quotas`, Settings → Quotas) cap pods, CPU, memory and disk budgets.
  - A container pod's disk budget alerts at 90%.
  - The usage history shows per-pod network traffic and volume size.
- 4.7 (`cloudify backups enable --point-in-time`, `cloudify backups restore --to-time`, "Restore to any moment" on a pod's Backups tab):
  - PostgreSQL archives its WAL into its own volume, each backup adds a base backup, and a restore replays WAL to the chosen moment.
  - MySQL and MariaDB keep binary logs; each dump records its position, and a restore imports the dump and replays the logs.
  - Change logs are uploaded every two minutes and kept 7 days by default.
  - Verified by `test/e2e/pitr-e2e.sh`: both engines restored to a moment between two inserts.
- Found and fixed on the way: a server that lost its last writes in a power cut kept outdated cluster state for good; it now gets them back from its peers when it returns.

Phase 4 is done. It shipped in 0.1.23 and runs on both real servers; moving a pod and replicating it between them was checked there too.

Still open from Phase 4 (placed here so they are not lost):
- Continuous replication of VM pods (they keep using snapshots: a VM disk would need dirty-block tracking).
- Failover for pods that share volumes (they must move as a group; today failover is refused for them).
- Two-server failover is verified only with the majority rule on three lab servers; the Cloudflare witness for two servers needs a run against real Cloudflare.
- Moves with near-zero downtime: copy while running using replication, then stop and copy only the last changes.
- UDP endpoints of a pod with copies go to the original only.
- Disk budgets are watched, not enforced: enforcing needs filesystem project quotas.

## Phase 5: Networking polish

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 5.1 | **HTTPS without Cloudflare** (opt-in) | Automatic Let's Encrypt certificates on servers with a public IP, with any DNS provider (manual records, or provider APIs over time). | M |
| 5.2 | **Endpoint options** | Path-based routing, redirects (www, HTTP→HTTPS), custom headers, and per-endpoint password or IP allowlist. Optionally protect an endpoint with Cloudflare Access. | M |
| 5.3 | **IPv6 and UDP gateway** | AAAA records for direct endpoints, and UDP forwarding through a gateway server, like TCP today. | M |
| 5.4 | **Private networks between pods** | Pods in a project reach each other by name (`db.myproject.internal`) on every server, over the mesh. Isolated from other projects. **Done for containers in 0.1.16** (pulled forward for compose import). Still open: VM pods in a project get the project's name service (today they are reachable by others but resolve names only through public DNS). Also still open: mark a pod as a cluster service that every server can reach over the mesh, such as a private registry or package cache running as a pod (from 2.4: today servers reach only their own pods, so a registry pod serves only its own server unless it has an endpoint). | M |
| 5.5 | **Wildcard and custom domains** | `*.apps.example.dev` for preview environments and many apps, plus domains outside Cloudflare. | S |
| 5.6 | **Outside-in endpoint checks** (from 1.5) | Check TCP endpoints from outside the cluster (for example a small Cloudflare Worker), so ports forwarded on a home router are monitored too. Today they are skipped because a server cannot test its own router from inside. | S |

Progress (lab-verified by `test/e2e/network-e2e.sh` on two servers, with a local ACME CA, Pebble):
- 5.1 (Settings → General → HTTPS without Cloudflare, `PUT /edge/direct`):
  - Chosen servers answer on ports 80 and 443 and get certificates on demand (TLS-ALPN-01 or HTTP-01), only for hostnames that have an endpoint. Port 80 redirects to HTTPS.
  - Endpoints on domains outside Cloudflare use it automatically. For a domain in Cloudflare, the server's A/AAAA records are published unproxied; for any other domain, the endpoint tells you which records to add.
  - Verified: a certificate issued by Pebble, the redirect, and no certificate for an unknown name.
- 5.2 (`cloudify endpoints set`, `--path`, `--redirect`, Options in an endpoint's menu):
  - Paths share a hostname (longest first), and the path can be stripped.
  - Redirect endpoints need no pod.
  - Response headers, HTTPS only, a password (bcrypt, rate-limited), and an IP allowlist. TCP and UDP endpoints take the allowlist too.
  - Cloudflare Access apps with an email or @domain policy.
  - Verified in the lab through both servers; Access is verified against the fake Cloudflare API only.
- 5.3: servers with a public IPv6 also listen for TCP and UDP endpoints on it and publish AAAA records. UDP is relayed over the mesh to pods on other servers, like TCP. Verified: UDP echo through both servers, and a TCP endpoint over IPv6.
- 5.4:
  - `--cluster-service` makes a pod reachable as `<name>.cluster.internal` from every pod on every server, and from every server's image pulls.
  - Verified: a pod on server 2 pushed to a registry pod on server 1, and server 2 pulled the image from it. A pod outside any project reaches it too (fixed in 0.1.25: before, only project pods used the name service).
  - VM pods in a project now get the project's name server too (not yet covered by an e2e).
- 5.5: `*.apps.example.dev` serves every name under it; a name with its own endpoint wins, and it needs no DNS record of its own. Verified in the lab.
- 5.6: a TCP endpoint forwarded on a home router is checked by another server in the cluster (one that is not behind the same address), so it is monitored too.

Still open from Phase 5 (placed here so they are not lost):
- Outside-in checks for a single server, or when every server shares one address: needs a checker outside the cluster, such as a small Cloudflare Worker.
- Run Cloudflare Access and Let's Encrypt (direct HTTPS) once against the real services; both are verified only against fakes (a fake Cloudflare API, and Pebble).
- An e2e for a VM pod resolving project names.
- Wildcard endpoints with direct HTTPS: they need DNS-01 certificates (a DNS provider API). Today wildcards use the tunnel.
- DNS provider APIs other than Cloudflare for direct HTTPS records.
- Kernel forwarding (DNAT) for IPv6 and for endpoints with an allowlist: they use the slower userspace relay.

## Phase 6: Teams and automation

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 6.1 | **Single sign-on** (opt-in) | OIDC sign-in with Google, GitHub, Microsoft, Authentik or Keycloak, with group-to-role mapping. | M |
| 6.2 | **Project-level permissions** | Grant people access to whole projects and environments, not one pod at a time. Exportable audit log. Project-scoped secrets visible only to the project's people (from 2.2: today projects share plain variables, and secrets are global or per pod). | S |
| 6.3 | **Config as code** (opt-in) | Export and import a project as YAML, apply it from Git (GitOps), and a Terraform provider. | M |
| 6.4 | **MCP server for AI agents** | Every CLI operation as tools for AI assistants, with the same permissions as the user. | S |
| 6.5 | **Personal notification preferences** (from 1.5) | Each user chooses which alerts reach them personally (their own email, Telegram, ntfy), scoped to the pods and projects they can see. Today channels are shared and set up by admins. | S |

Progress (lab-verified by `test/e2e/teams-e2e.sh` on two servers):
- 6.1 (Settings → Single sign-on, `cloudify sso`):
  - Google, Microsoft, Authentik, Keycloak or any OpenID Connect provider, and GitHub (organizations and org/team as groups).
  - People link a provider on their account page, or get an account on first sign-in, optionally only with verified email domains or groups. Groups map to roles at every sign-in.
  - PKCE, a nonce, and a sealed state cookie, so the callback works on any server.
  - Provider sign-ins rely on the provider's second factor.
  - Verified against a real provider (Dex, as a pod), and GitHub against a fake API.
- 6.2:
  - Grants on `project:<p>` or `project:<p>/<env>` cover the pods in it (People panel on a project, `cloudify projects share`), with viewer, developer and admin levels. Nobody can hand out more than they hold.
  - Project-scoped secrets (pod > environment > project > machine > global), visible only to the project's people.
  - The audit log filters by time, person, action and project, and downloads as CSV or NDJSON (`cloudify audit`, Audit → Export).
  - Found on the way: once `pods.create` could be scoped to a project, compose deploys and redirect endpoints only checked "holds it anywhere". Both now check the exact scope.
- 6.3:
  - Project files (`cloudify projects export`, `cloudify apply -f`, Download/Apply a project file in the console): environments, variables, pods, endpoints and the secret names pods need.
  - A plan comes first, `--prune` is optional, and permissions are checked per change. Applying an unchanged file changes nothing.
  - GitOps: `repos add --kind config` applies the file on every push, with the connecting person's permissions at that time.
  - Terraform provider in `terraform/`: `cloudify_project` (a project file; drift shows as a diff; destroy needs `allow_destroy`) and `cloudify_secret`. Verified with the real terraform CLI.
- 6.4: `cloudify mcp` offers every CLI command as an MCP tool, running as the signed-in person, with read-only and destructive hints. `--read-only` offers only the read-only tools.
- 6.5 (Account → My notifications, `cloudify notify mine`):
  - Each person's own email (through an admin-chosen relay), Telegram, ntfy, Discord, Slack or webhook channels. They get only alerts about what they may see, optionally only some projects or pods.
  - Personal webhooks only reach public addresses.
  - Alerts raised by servers on older versions are picked up from the history by an updated server.

Still open from Phase 6 (placed here so they are not lost):
- Terraform Registry: the public repository mathiassol/terraform-provider-cloudify and its signed v0.1.0 release exist (published from `terraform/` by the terraform-provider workflow); the owner still has to add the signing key and click Publish on registry.terraform.io.
- Run single sign-on once against the real Google, GitHub and Microsoft. Verified only with Dex and a fake GitHub API.
- Servers on older versions answer neither the sign-in provider routes nor project file routes, and do not apply project grants (people get less access there, not more). Update every server to use them fully.
- A project-scoped audit view for project admins (today the audit log needs `audit.view` on everything).
- GitOps for several project files in one repository, and a pull-request preview of what a config change would do.
- Remove a project's secrets when the project is deleted (today they stay until removed by hand).
- Personal notification delivery to private addresses for trusted admins (personal webhooks are public-only for everyone).

## Phase 7: Easy to switch to (migration)

Why: people already run things somewhere. Moving must be a guided import, not a rebuild.

| # | Feature | What it means | Effort |
|---|---------|---------------|--------|
| 7.1 | **Adopt existing Docker containers** | On a server being added, find running Docker containers and their volumes, and offer to bring them over as pods with their data. | M |
| 7.2 | **Import from other platforms** | Coolify, Dokploy and CapRover projects (they are compose and JSON underneath) and Portainer stacks. Each import shows what maps cleanly and what doesn't. | M each |
| 7.3 | **Game servers from Pterodactyl/Pelican** | Import eggs (server templates for hundreds of games) and existing servers with their files. Startup variables become pod settings. | M |
| 7.4 | **Game server essentials** | A console with command input, scheduled restarts and commands, player counts, and per-server sub-users (on top of permissions). | M |

Done when: someone on Coolify or Pterodactyl moves their setup in an afternoon.

Progress (lab-verified by `test/e2e/migrate-e2e.sh` on two servers, one of them already running Docker):
- 7.1 (Migrate → Docker, `cloudify migrate docker ls|adopt`):
  - Running and stopped containers become pods with their image, command, variables, ports, restart policy, limits and data. Named volumes and bind-mounted folders are copied with their owners; small bind-mounted files become pod files.
  - Compose projects become projects, and services keep their names, so they still find each other.
  - Images that exist only on that server are copied over.
  - The container is stopped in Docker with its restart policy set to "no", so it does not come back at boot. `--keep-docker` leaves it running.
  - Each container shows a plan first, with notes on what does not carry over.
- 7.2 (Migrate → Other platform, `cloudify migrate platform scan|import`):
  - Coolify (applications, services, databases), Dokploy (applications, compose, databases), CapRover (apps) and Portainer (stacks).
  - Apps built from Git become connected repositories, image apps become pods, and compose stacks go through the compose import. Domains become endpoints.
  - Each app shows whether it maps cleanly, with notes on what does not.
  - Portainer is verified against the real thing. Coolify, Dokploy and CapRover are verified against stand-ins built from their API documentation.
- 7.3:
  - Eggs (PTDL_v1, PTDL_v2 and Pelican's format) become templates (`cloudify migrate egg`, Migrate → Egg). Startup variables become template settings, and the egg's install script runs once before the first start.
  - Config files (properties, ini, yaml, json, file) are kept in step with the settings at every start, and the stop command stops the server cleanly.
  - Existing servers on a Pterodactyl or Pelican panel (`cloudify migrate pterodactyl scan|import`) come over with their settings, ports, limits and files (owned by the same user as under Wings). The server on the panel is stopped first.
  - Verified with the real Paper egg and a stand-in panel.
- 7.4:
  - A console for container pods (`--console`): type commands from the Logs tab, `cloudify console`, or a schedule.
  - Player counts for Minecraft and Steam (A2S) games (`--query minecraft:25565`), shown on the pod.
  - Scheduled restarts and stops can warn players over the console first.
  - New permissions `pods.console` and `pods.power`, and a "Game server" access level in Share, for sub-users who may start, stop, use the console and files but not change settings or open a shell.
  - "Run the install again" in the pod menu.
- Released as v0.1.27 and installed on both servers. On the real cluster, the Paper egg installed, started, showed 0/20 players, took console commands and stopped cleanly with its stop command.

Still open from Phase 7 (placed here so they are not lost):
- Run the platform imports once against real Coolify, Dokploy and CapRover servers, and the game server import against a real Pterodactyl and Pelican panel. Verified only against stand-ins.
- Platform imports do not copy data. Adopting the old server's Docker containers brings it, but that needs Cloudify on that server.
- Egg config parsers `xml`, and egg variable rules (`required|integer|between:..`) checked when a setting is changed.
- A browser of the public egg collections, so people pick a game instead of pasting an egg's address.
- Docker networks other than the compose default, `links`, and swarm services are listed as notes, not converted.
- A console for VM and sandbox pods (today only container pods).
- Egg stop commands that are a signal other than `^C` (for example `^D`) are treated as a plain stop.
- Player counts for other query protocols (GameSpy, Bedrock's RakNet ping).

## Phase 8: Ready for everyone (quality)

| # | Item | Effort |
|---|------|--------|
| 8.1 | Documentation site: getting started, guides per feature, provider guides (Hetzner, netcup, Scaleway, OVH, home servers) | M |
| 8.2 | Verified platforms: Debian 12/13, Ubuntu 22.04/24.04, Raspberry Pi and other arm64 boards; tested on every release | M |
| 8.3 | External security review and a published security policy | M |
| 8.4 | Upgrade tests from every earlier release, plus long-running soak tests across sites | M |
| 8.5 | Accessibility and mobile pass on the console | S |

Progress:
- 8.1: a documentation site in `site/` (VitePress, published by the `docs` workflow to GitHub Pages): getting started, a page per feature, provider guides (Hetzner, netcup, Scaleway, OVHcloud, home servers and Raspberry Pi), the security model, ports and paths, and a CLI reference generated from the CLI. CI fails when the reference is stale or a page links nowhere. Checking the pages against the code found four bugs (fixed).
- 8.2: `test/e2e/platforms-e2e.sh` installs, runs container and gVisor pods behind an endpoint, reboots and updates on Debian 12/13 and Ubuntu 22.04/24.04, amd64 or arm64. The `platforms` workflow runs it for every published release (previous release → new one through the real signed channel) on amd64 and arm64 runners. The installer now checks for the cgroup memory controller that Raspberry Pi OS leaves off, and warns about 16K-page kernels.
- 8.3:
  - `SECURITY.md`: private reporting through GitHub advisories, the latest release gets fixes.
  - Dependencies: govulncheck found 31 reachable vulnerabilities (go-git, containerd, grpc, x/net, the Go standard library and more), all fixed by updates and a pinned Go 1.27.5. govulncheck and npm audit run on every push and weekly (`security` workflow).
  - An internal review of four attack surfaces (accounts and permissions, cluster trust and updates, pod isolation, the edge and server-side requests), done the way an outside firm would, found and fixed: host file writes as root through config files, the console pipe, sandbox logs and archive restores (PITR, Pterodactyl, snapshots); borrowing another pod's volume, global secrets and other projects' data through pod edits; template deploys skipping the advanced-options check; endpoint hijacking of the console and other tenants' hostnames; settings admins reaching the cluster keys through backups; SSO issuer swaps signing in as other users; access tokens turning into full sessions via passkeys; local repositories cloned through Git addresses; removed servers still trusted by the others; spoofable client addresses for sign-in limits; pods reaching cloud metadata (where setup-script join tokens live). Pods also get Docker's default seccomp filter now.
- 8.4: `test/e2e/upgrade-e2e.sh` starts from every published release (its own installer, CLI and signature from GitHub), seeds state, updates through that release's own updater to the current source and checks everything survived. `test/e2e/soak-e2e.sh` runs three servers with WAN latency and loss through hours of churn (pods, moves, restarts, a server cut off) and checks convergence, data, availability and resource growth. `docs/RELEASING.md` lists them as release checks.
- 8.5: an axe-core audit (WCAG 2.2 AA) of every console page in light and dark, desktop and phone width: contrast, names for meters and selects, keyboard access to wide tables, phone overflow and touch-target sizes. Now clean.
- Lab results before release: the ten existing e2e suites pass with all fixes; platforms pass on Debian 12/13 and Ubuntu 22.04/24.04 (the run found that current gVisor needs containerd 2: Debian 13 now gets gVisor 20260928, Debian 12 runs without sandboxes); every release from 0.1.0 to 0.1.27 upgrades to this source with its state; a 90-minute soak across three simulated sites kept 99.8% availability with no growth.
- On GitHub runners, the published 0.1.27 updates to 0.1.28 on Ubuntu 22.04 and 24.04, amd64 and arm64 (arm64 emulated); the first runs found the updater's GitHub API limit (fixed on main) and a test timeout under emulation.
- Released as v0.1.28 and installed on both servers. On the real cluster, pods run under the seccomp filter, cannot reach the metadata address, and still reach the internet.

- Repository hardening (after 0.1.28): Dependabot alerts, malware alerts, grouped security and weekly version updates (.github/dependabot.yml); secret scanning with push protection; private vulnerability reporting; CodeQL (extended queries) on every push; actions pinned to commits with read-only tokens; rulesets protect main from force pushes and release tags from being moved or deleted. CodeQL's first run (112 alerts) led to fixes: a MySQL point-in-time backup could read or overwrite server files through change-log names; unchecked names in peer snapshot deletes, failed moves and log downloads; VM SSH host keys are now pinned. The rest were reviewed and dismissed with reasons. Released as v0.1.29 (with the updater fallback for GitHub's API limit) and installed on both servers. Both servers (Debian 13) were switched to gVisor 20260928; sandbox pods run on both again.
- The documentation site is live at https://mathiassol.github.io/cloudify/; GitHub private vulnerability reporting is on. v0.1.30 added `cloudify dns add` (TXT, MX, CNAME, A, AAAA) and Add record on the DNS page.
Still open from Phase 8 (placed here so they are not lost):
- An external security review by an independent firm (needs the owner to commission one); the internal review above is the stand-in. A scope document for requesting quotes exists (Claude Docs: "Cloudify security review scope").
- Secret scanning for generic patterns and validity checks need GitHub Secret Protection (paid); not enabled.
- Run Cloudify on a real Raspberry Pi and other arm64 boards (verified only in emulation and on arm64 CI runners; the owner has no board for now), and the soak test across real sites.
- On emulated arm64 CI runners, the gVisor sandbox pod on Debian 13 (gVisor 20260928 with containerd 1.7) sometimes stops right after it starts ("cannot exec in a stopped state"). It failed in four runs on 2026-12-17 and passed in a CI rerun and in the lab (emulated on x86). The test now retries and prints the runsc and containerd logs when it fails. Find the cause from the next failure's logs, or on real arm64 hardware.
- Security follow-ups found in the review, not yet done:
  - The master key now rotates when a server is removed (or with `cloudify system rotate-keys`): the switch waits until every remaining server holds the new key, everyone signs in again once, and stored secrets are re-sealed. Still open: the cluster CA key is not rotated. A removed server can still issue certificates, but incoming peer connections check each server's key pin and refuse removed servers, so they are useless there; they could only impersonate the cluster to a server dialing out (next item) or joining, which needs a position on the network path. The SSH gateway's host key is still derived from the first key generation, so a removed server can impersonate the gateway's host key indefinitely (it would also need to intercept the console connection); an owner-triggered host-key rotation, documented as making every `cloudify ssh` client accept the key again, is not built yet. Credentials a removed server could read before (secrets, Cloudflare and registry tokens) are re-sealed but not changed: replace them at their source if that server is not trusted. Once the key was rotated, updates and rollbacks to versions before key rotation are refused, and recovery files with several key generations use format 2, which older versions refuse to restore.
  - Pin peer certificates when dialing out too (today only incoming connections check the pin); servers on older versions have no pin until they update.
  - Single-use join tokens can be used once per server before replication catches up.
  - Provider setup scripts: consider approval on by default (their tokens are reusable and live in cloud metadata).
  - Tunnel endpoints with Cloudflare Access are reachable by sending their Host header straight to a public console port; check the `Cf-Access-Jwt-Assertion` header.
  - A specific hostname under someone else's wildcard can still take paths from it; other servers' custom mesh ports are not reserved as public ports.
  - Filter terminal escape sequences in `cloudify logs` output; run QEMU with `-sandbox on` and without root; check whether BuildKit `RUN` steps can reach the server's localhost; narrow the console's CSP `connect-src`.
  - Project file dry runs do not yet report volume-borrowing or secret-scope refusals; they show up when applied.
  - During a rolling update older servers still trust client address headers, and an older server saving a pod drops its secret-scope pin.
  - Grants and snapshots of a deleted pod may apply to a new pod with the same name (unconfirmed).

---

## Order and reasoning

1. **Phase 1** first: it is what makes Cloudify safe to trust with real data.
2. **Compose import (2.1)** next. It unlocks the catalog and makes migrating from other
   platforms cheap (7.2 builds on it).
3. **Phase 3** turns Cloudify into a developer platform, where most competitors put their
   main feature.
4. **Phase 4** is our own advantage; 4.1 and 4.2 are small, can be done early, and help
   anyone testing with two servers.
5. Phases 5–8 run alongside, pulled forward when users ask.

## Already done

Masterless clustering · containers, gVisor sandboxes and KVM VMs · WireGuard mesh with
NAT traversal and Cloudflare relay · HTTP, TCP and UDP endpoints with direct/UPnP/gateway
reachability · DNS management · signed updates with automatic rollback · users, roles,
invites, TOTP and passkeys · SSH key management and server access overview · provider
setup scripts with approval · snapshots to peers · secrets · web terminal, files, SSH and
SFTP · CLI, AI agent guide and private `cloudify forward`.
