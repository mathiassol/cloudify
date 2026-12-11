# cloudify migrate

Bring things over: game server eggs and panels, Docker containers, Coolify, Dokploy, CapRover, Portainer

## cloudify migrate docker

Adopt Docker containers running on a Cloudify server

### cloudify migrate docker adopt

Turn Docker containers into pods, with their data

```sh
cloudify migrate docker adopt <container[=pod]>... [flags]
```

```text
Copies each container's settings and data (named volumes and bind-mounted folders,
with their owners) into a pod on the same server, stops the container in Docker and
switches off its restart policy. Compose projects become Cloudify projects, and
services keep their names inside them.
```

Examples:

```sh
cloudify migrate docker adopt nextcloud nextcloud-db --node server1
cloudify migrate docker adopt web=shop-web --domain example.dev   # ports Docker published become web.example.dev:<port>
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--domain` |  | publish the ports Docker published as &lt;pod&gt;.&lt;domain&gt; |
| `-f`, `--follow` | `true` | wait and show progress |
| `--keep-docker` |  | leave the containers running in Docker (the data is copied while in use) |
| `--node` |  | the server Docker runs on |

### cloudify migrate docker ls

List a server's Docker containers and what each becomes

```sh
cloudify migrate docker ls [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--node` |  | the server Docker runs on (default: the one you are connected to) |

## cloudify migrate egg

Import a Pterodactyl or Pelican egg as a template

```sh
cloudify migrate egg <url|file.json>
```

```text
Turns an egg into a Cloudify template: its variables become settings, its install
script runs once before the first start, and its console works in Cloudify. Deploy it
with cloudify deploy egg-<name>.
```

Examples:

```sh
cloudify migrate egg https://raw.githubusercontent.com/pelican-eggs/minecraft/main/java/paper/egg-paper.json
cloudify migrate egg ./egg-valheim.json
cloudify deploy egg-paper --name survival --set port=25565 --set eula=true
```

## cloudify migrate jobs

Show imports and their progress

```sh
cloudify migrate jobs [id] [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-f`, `--follow` |  | wait for it to finish |

## cloudify migrate platform

Import apps from Coolify, Dokploy, CapRover or Portainer

### cloudify migrate platform import

Import chosen apps

```sh
cloudify migrate platform import <coolify|dokploy|caprover|portainer> [flags]
```

Examples:

```sh
cloudify migrate platform import coolify --url https://coolify.example.com --token … --app a1b2 --app c3d4 --domains
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--app` |  | app id from scan (repeatable) |
| `--domains` |  | publish the apps' domains as endpoints |
| `--node` |  | the server to put new pods on (default: automatic) |
| `--token` |  | API token (Coolify), API key (Dokploy), access token (Portainer) or password (CapRover); or CLOUDIFY_PLATFORM_TOKEN |
| `--url` |  | the platform's address |

### cloudify migrate platform scan

List the apps and what each becomes

```sh
cloudify migrate platform scan <coolify|dokploy|caprover|portainer> [flags]
```

Examples:

```sh
cloudify migrate platform scan coolify --url https://coolify.example.com --token …
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--token` |  | API token (Coolify), API key (Dokploy), access token (Portainer) or password (CapRover); or CLOUDIFY_PLATFORM_TOKEN |
| `--url` |  | the platform's address |

## cloudify migrate pterodactyl

Import servers from a Pterodactyl or Pelican panel

Also: `pelican`

### cloudify migrate pterodactyl import

Import servers (with their files) onto a Cloudify server

```sh
cloudify migrate pterodactyl import [flags]
```

Examples:

```sh
cloudify migrate pterodactyl import --url https://panel.example.com --app-key ptla_… --client-key ptlc_… \
--server 7 --server 9=lobby --node server2 --stop-source --start --follow
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--app-key` |  | an application API key, ptla_… (or CLOUDIFY_PANEL_APP_KEY) |
| `--client-key` |  | a client API key, ptlc_…, of a user with access to the servers (or CLOUDIFY_PANEL_CLIENT_KEY) |
| `--copy-files` | `true` | copy the servers' files |
| `-f`, `--follow` |  | wait and show progress |
| `--node` |  | the Cloudify server to put them on (default: the one you are connected to) |
| `--server` |  | panel server id, optionally =pod-name (repeatable) |
| `--start` |  | start the pods once imported |
| `--stop-source` |  | stop each server on the panel first, so its files are copied unchanging |
| `--url` |  | the panel's address, e.g. https://panel.example.com |

### cloudify migrate pterodactyl scan

List the panel's servers and what each becomes

```sh
cloudify migrate pterodactyl scan [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--app-key` |  | an application API key, ptla_… (or CLOUDIFY_PANEL_APP_KEY) |
| `--url` |  | the panel's address, e.g. https://panel.example.com |

