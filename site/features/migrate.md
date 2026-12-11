# Migrate to Cloudify

This page covers bringing what you already run into Cloudify: Docker containers with their data, apps from Coolify, Dokploy, CapRover and Portainer, and game servers from Pterodactyl or Pelican. It ends with two walkthroughs.

Everything here is on the **Migrate** page of the console and under `cloudify migrate` in the CLI. You need the `pods.create` permission. Each import shows a plan first, with notes on what does not carry over.

| Source | What comes over | Data |
|--------|-----------------|------|
| **Docker** on a Cloudify server | Containers, their settings and compose projects | Yes: volumes and bind-mounted folders |
| **Coolify, Dokploy, CapRover, Portainer** | Apps, compose stacks, databases, domains | No: data stays on the old server |
| **Pterodactyl or Pelican panel** | Game servers, their egg settings, ports and limits | Yes: the server files |
| **Egg** (a file or address) | A template you deploy game servers from | Not applicable |

## Adopt Docker containers

Use this when a server runs containers in Docker and you install Cloudify on that same server (see [add servers](/guide/add-servers)). Each container becomes a pod on that server.

What carries over:

- the image, command, environment variables, ports, restart policy and CPU and memory limits;
- named volumes and bind-mounted folders, copied with their owners; small bind-mounted files (up to 256 KiB) become pod files;
- compose projects, which become Cloudify projects. Services keep their names, so they still find each other;
- images that exist only on that server (built there), which are copied from Docker.

After copying, the container is stopped in Docker and its restart policy is set to "no", so it does not come back at boot.

### In the console

**Migrate → Docker**. Choose the server Docker runs on. The page lists its containers, the data each one has and what it becomes. For each container you can change the **Pod name**. Options:

- **Publish their ports under**: a domain. Ports Docker published become `<pod>.<domain>` on the same public ports.
- **Leave them running in Docker**: the data is then copied while in use. Stop the containers yourself before you switch over.

### With the CLI

```sh
cloudify migrate docker ls --node server1
cloudify migrate docker adopt nextcloud nextcloud-db --node server1
cloudify migrate docker adopt web=shop-web --domain example.dev
```

| Flag | What it does |
|------|--------------|
| `--node` | The server Docker runs on (default: the one you are connected to) |
| `--domain` | Publish the ports Docker published as `<pod>.<domain>` |
| `--keep-docker` | Leave the containers running in Docker (the data is copied while in use) |
| `-f`, `--follow` | Wait and show progress (on by default) |

`container=pod` gives the pod a different name.

### What is not adopted

The plan lists these as notes:

- bind-mounted files bigger than 256 KiB, and mounts of other types (such as tmpfs);
- Traefik labels: give the pod an [endpoint](/features/domains-and-endpoints) instead;
- Docker networks other than the compose default, `links`, and swarm services;
- containers with privileged mode, host network, capabilities or devices need the `pods.advanced` permission to adopt (see [advanced options](/features/advanced-options)).

## Import from Coolify, Dokploy, CapRover or Portainer

Cloudify reads the other platform through its API and recreates what it finds.

| Platform | What it reads | Credential |
|----------|---------------|------------|
| Coolify | Applications, services, databases | API token: Keys & Tokens → API tokens (read access, with "view sensitive data" for passwords) |
| Dokploy | Applications, compose, databases | API key: Settings → Profile → API/CLI → Generate API key |
| CapRover | Apps | The password you sign in to CapRover with |
| Portainer | Stacks | Access token: My account → Access tokens → Add access token |

How things map:

- **Apps built from Git** become [connected repositories](/features/git-deploys) that build on Cloudify. Apps built with Nixpacks or another builder are built with Railpack, which detects the same languages.
- **Image apps** become pods.
- **Compose stacks** (Coolify compose apps and one-click services, Dokploy compose, Portainer stacks) go through the [compose import](/features/compose-and-projects).
- **Databases**: Coolify PostgreSQL, MySQL, MariaDB, Redis and MongoDB, and Dokploy Postgres, MySQL, MariaDB, Redis and Mongo, become database pods.
- **Domains** become endpoints, if you choose to publish them.
- Projects and environments on the platform become Cloudify projects and environments where the platform has them.

Each app is marked as mapping cleanly or not, with notes. Things that are not imported, or only partly:

- **Data.** Volumes and database contents stay on the old server. To bring them, install Cloudify on the old server and adopt its Docker containers, or restore a backup.
- Dokploy apps deployed from an uploaded archive: connect their code from Git instead.
- Dokploy mounts other than named volumes, and CapRover folders on the server.
- CapRover images built on CapRover live in its registry: add that [registry](/features/registries), or deploy the code from Git.
- CapRover ports published on the server: add a TCP endpoint for each.
- Portainer Kubernetes stacks. For swarm stacks, `deploy.placement` and swarm-only options are ignored.
- Portainer stacks deployed from Git are imported from their compose file; connect the repository with `--kind compose` if you want to keep deploying from Git.
- Repositories are connected without a login. A private repository needs its access set up again (see [Git deploys](/features/git-deploys)).

### In the console

**Migrate → Other platform**. Choose the **Platform**, enter its **Address** and credential, and scan. Pick the apps, choose where to **Put them on**, and whether to **Publish their domains here**.

### With the CLI

```sh
cloudify migrate platform scan coolify --url https://coolify.example.dev --token ...
cloudify migrate platform import coolify --url https://coolify.example.dev --token ... \
  --app a1b2 --app c3d4 --domains
```

The first argument is `coolify`, `dokploy`, `caprover` or `portainer`. Instead of `--token` you can set `CLOUDIFY_PLATFORM_TOKEN`.

| Flag | What it does |
|------|--------------|
| `--url` | The platform's address |
| `--token` | API token (Coolify), API key (Dokploy), access token (Portainer) or password (CapRover) |
| `--app` | An app id from `scan`; repeatable |
| `--domains` | Publish the apps' domains as endpoints |
| `--node` | The server to put new pods on (default: automatic) |

::: tip
If a domain already has DNS records in Cloudflare, such as ones pointing at the old platform, the import does not replace them, and that endpoint is not created; the import's result lists such domains. When you are ready to switch, add it with `cloudify endpoints add <host> --pod <pod> --port <port> --replace-dns`.
:::

## Game servers from Pterodactyl or Pelican

### Import an egg

Eggs are server templates for hundreds of games. An imported egg becomes a template:

- its variables become template settings;
- its install script runs once before the first start;
- its config files (properties, ini, yaml, json, file) are kept in step with the settings at every start;
- its stop command stops the server cleanly, and its console works in Cloudify.

In the console: **Migrate → Egg**. Paste the egg's address (for example from github.com/pelican-eggs) or its JSON, then **Deploy a server from it**.

```sh
cloudify migrate egg https://raw.githubusercontent.com/pelican-eggs/minecraft/main/java/paper/egg-paper.json
cloudify migrate egg ./egg-valheim.json
cloudify deploy egg-paper --name survival --set port=25565 --set eula=true
```

The template id is `egg-` followed by the egg's name. Eggs in the PTDL_v1, PTDL_v2 and Pelican formats work. See [game servers](/features/game-servers) for running them.

Egg templates in the [catalog](/features/catalog) can be removed with `cloudify templates rm <id>`; pods deployed from them keep running.

### Import servers from a panel

Existing servers come over with their egg's settings, ports, memory, CPU and disk limits, and their files. Files keep the same owner as under Wings, so the server can still write them. Imported servers are marked as installed, so the egg's install script does not run over their files.

You need two keys from the panel:

- **Application API key** (`ptla_...`): Admin → Application API, with read access to servers and nests/eggs.
- **Client API key** (`ptlc_...`): Account → API credentials, of a user who can open the servers. It is used to copy their files.

In the console: **Migrate → Game panel**. Enter the **Panel address** and both keys, and scan. Pick the servers, their **Pod name**, and where to **Put them on**. Options:

- **Stop each server on the panel while copying** (recommended): the world files do not change mid-copy.
- **Start them here when copied**.

The panel and its nodes are not changed, except that servers are stopped while their files are copied.

```sh
cloudify migrate pterodactyl scan --url https://panel.example.dev --app-key ptla_...
cloudify migrate pterodactyl import --url https://panel.example.dev --app-key ptla_... --client-key ptlc_... \
  --server 7 --server 9=lobby --node server2 --stop-source --start --follow
```

`pelican` works as another name for `pterodactyl`. Instead of the key flags you can set `CLOUDIFY_PANEL_APP_KEY` and `CLOUDIFY_PANEL_CLIENT_KEY`.

| Flag | What it does |
|------|--------------|
| `--url` | The panel's address |
| `--app-key` | An application API key, `ptla_...` |
| `--client-key` | A client API key, `ptlc_...` (import only) |
| `--server` | A panel server id, optionally `=pod-name`; repeatable |
| `--node` | The Cloudify server to put them on (default: the one you are connected to) |
| `--copy-files` | Copy the servers' files (default on) |
| `--stop-source` | Stop each server on the panel first (off by default in the CLI, on in the console) |
| `--start` | Start the pods once imported |
| `-f`, `--follow` | Wait and show progress |

Notes the scan can show:

- extra ports: added to the pod; publish them as endpoints if players use them;
- servers suspended on the panel;
- an egg that could not be read: then there is no install script, config files or stop command.

## Follow an import

Imports run in the background:

```sh
cloudify migrate jobs              # imports and their progress
cloudify migrate jobs <id> --follow
```

## Walkthrough: moving from Coolify in an afternoon

1. **Install Cloudify** on a server ([install](/guide/install)) and connect your domain.
2. **Create a Coolify API token** with read access and "view sensitive data", so passwords come along.
3. **Scan**: **Migrate → Other platform → Coolify**, or:
   ```sh
   cloudify migrate platform scan coolify --url https://coolify.example.dev --token ...
   ```
   Read the notes for each app.
4. **Import** the apps, without publishing domains yet:
   ```sh
   cloudify migrate platform import coolify --url https://coolify.example.dev --token ... --app <id> --app <id>
   ```
   Git apps start building; follow them on the **Git** page or with `cloudify repos logs <name> --follow`.
5. **Bring the data.** The import does not copy volumes or database contents. Either:
   - install Cloudify on the Coolify server too ([add servers](/guide/add-servers)) and adopt the containers that hold data under **Migrate → Docker**; or
   - dump each database on the old server and load it into the new database pod (for example with `cloudify cp` and `cloudify exec`, see [files, terminal and SSH](/features/files-terminal-ssh)).
6. **Check** each app on its pod page: logs, and a temporary endpoint if you want to try it.
7. **Switch over**: stop the app in Coolify, then publish its domain with `cloudify endpoints add <host> --pod <pod> --port <port> --replace-dns`.
8. Set up [backups](/features/backups) for the new pods.

## Walkthrough: moving from Pterodactyl

1. **Install Cloudify** on the server that will run the games ([install](/guide/install)).
2. **Create the two keys** on the panel: an application API key (read access to servers and nests/eggs) and a client API key of a user who can open the servers.
3. **Scan**: **Migrate → Game panel**, or `cloudify migrate pterodactyl scan`. Check each server's notes.
4. **Import** with **Stop each server on the panel while copying** on, and choose **Start them here when copied**. Watch the progress until it finishes.
5. **Publish the game port** so players can join:
   ```sh
   cloudify endpoints add mc.example.dev --pod survival --port 25565 --kind tcp --srv minecraft
   ```
   See [game servers](/features/game-servers) for UDP games and more.
6. **Give your sub-users access**: on the pod, **Share → Game server**. Panel sub-users are not imported.
7. **Recreate schedules** such as nightly restarts in the pod's **Schedule** tab. Panel schedules are not imported.
8. When everything works, remove the servers from the panel.

## Limits

- Platform imports do not copy data. Adopting the old server's Docker containers brings it, but that needs Cloudify on that server.
- The Coolify, Dokploy and CapRover imports are tested against stand-ins built from their API documentation, and the panel import against a stand-in panel. Portainer is tested against the real thing. Check the plan carefully.
- Egg config files in `xml` format are not kept in step yet, and egg variable rules (such as `required|integer|between:..`) are not checked when you change a setting.
- There is no browser for the public egg collections yet; paste an egg's address.
- Docker networks other than the compose default, `links`, and swarm services are listed as notes, not converted.

## Related

- [Game servers](/features/game-servers)
- [Compose and projects](/features/compose-and-projects)
- [Git deploys](/features/git-deploys)
