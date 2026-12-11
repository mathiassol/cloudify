# App catalog

The app catalog has ready-made apps such as Nextcloud, Immich, Vaultwarden and Jellyfin. You pick one, answer a few questions, and it runs as a [project](/features/compose-and-projects): every service a pod, with its database, health checks and backup settings already worked out. This page also shows how to add community catalogs and how to describe your own apps.

## Built-in apps

| Category | Apps |
|---|---|
| Productivity | FreshRSS, linkding, Memos, n8n, Nextcloud, Paperless-ngx, Stirling PDF, Syncthing, Wiki.js |
| Media | Audiobookshelf, Jellyfin, Navidrome |
| Photos | Immich |
| Development | Gitea |
| Monitoring | Grafana, Uptime Kuma |
| Security | Vaultwarden |
| Home | Home Assistant, Mealie |
| Communication | Gotify, ntfy |
| Finance | Actual Budget |
| Websites | Ghost, WordPress |

The catalog grows over time; apps are added once they are verified to run. Each app shows the resources it needs (all its services together), so check that a server has room before you deploy. Immich is the largest: it asks for 2 CPU cores, 4 GB of memory and 50 GB of disk.

## Deploy an app

### In the console

1. Open **Apps**. Search, or pick a **Category**.
2. Click an app to see what it needs (**Needs about**), its **Website**, and what **You will be asked for**. Click **Deploy**.
3. Choose the **Project** name and **Environment**, and fill in the values the app asks for. Passwords can be generated for you.
4. The **Compose file** is shown and you can change it before deploying.
5. Click **Check**, read the plan, then **Deploy**.

After deploying, the app's notes tell you what to do next, for example which port to publish and how to log in the first time.

### With the CLI

```sh
cloudify apps ls
cloudify apps ls photo                     # search
cloudify apps ls --category Media
cloudify apps show vaultwarden             # needs, variables and compose file
cloudify apps deploy vaultwarden -p vault --var DOMAIN=https://vault.example.dev
```

| Flag | Meaning |
|---|---|
| `-p`, `--project` | Project name (default: the app's id) |
| `--env-name` | Project environment (default `production`) |
| `--var NAME=VALUE` | A value the app asks for (repeatable) |
| `--node` | Server for the pods (default: automatic) |

The CLI shows the plan and asks before deploying (`--yes` skips the question). Values the app generates are printed once and kept encrypted with the stack; the console shows them again when you edit the project's compose file. A required value without a default must be given with `--var`.

### After deploying

Most apps need a public address. Open the pod that serves the web interface, go to its **Endpoints** tab and add a hostname, or use `cloudify endpoints add` (see [Domains and endpoints](/features/domains-and-endpoints)). The app's notes say which port.

To change a setting later, open the project and click **Update compose file**. To remove the app, delete its project with its pods (see [Compose and projects](/features/compose-and-projects#delete-a-project)).

## Community catalogs

A community catalog is a Git repository with more apps. Cloudify fetches it when you add it and again every day.

::: warning
Only add catalogs you trust. Their apps run on your servers.
:::

In the console, use **Community catalogs** at the bottom of the **Apps** page and click **Add catalog**. Give the **Repository address** (an `https://` address of a public Git repository) and, if needed, a **Branch or tag**.

```sh
cloudify apps sources add https://github.com/owner/cloudify-apps
cloudify apps sources add https://github.com/owner/cloudify-apps --ref v2 --name "Owner's apps"
cloudify apps sources ls
cloudify apps sources sync <id>        # fetch again now
cloudify apps sources rm <id>          # deployed apps stay
```

Community apps show a **Community** badge. An app that cannot be read shows **Invalid**, with the reason. Adding and removing catalogs needs the **Cluster settings** permission (`settings.manage`); deploying an app needs **Create pods**.

### Make your own catalog

A catalog is a repository with one folder per app:

```text
apps/
  myapp/
    app.yaml       # what the app is and what it asks for
    compose.yaml   # the compose file (or put it inline in app.yaml as compose:)
```

An `app.yaml`, based on the built-in Vaultwarden app:

```yaml
id: vaultwarden
name: Vaultwarden
description: Password manager compatible with the Bitwarden apps and browser extensions.
category: Security
tags: [passwords, bitwarden]
website: https://github.com/dani-garcia/vaultwarden
resources: {cpu: 0.25, memoryMB: 128, diskGB: 1}
variables:
  - name: DOMAIN
    label: Public address
    help: The https:// address people use, e.g. https://vault.example.com.
    required: true
  - name: SIGNUPS_ALLOWED
    label: Allow sign-ups
    default: "true"
notes: |
  Publish port 80 as an HTTPS endpoint.
compose: |
  services:
    vaultwarden:
      image: vaultwarden/server:latest
      environment:
        DOMAIN: ${DOMAIN}
        SIGNUPS_ALLOWED: ${SIGNUPS_ALLOWED:-true}
      volumes:
        - data:/data
      ports:
        - "8080:80"
      labels:
        cloudify.health: "http:80/alive"
  volumes:
    data:
```

| Field | Meaning |
|---|---|
| `id` | Lowercase letters, digits and `-`. Must be unique in the catalog |
| `name`, `description` | Required |
| `category` | One of Productivity, Media, Photos, Development, Monitoring, Security, Home, Communication, Finance, Websites, Databases, Games, Other |
| `tags`, `website`, `icon` | Optional. `icon` is an emoji or a short text |
| `resources` | What the app needs in total: `cpu`, `memoryMB`, `diskGB` |
| `variables` | Values to ask for. Each has `name` (the `${NAME}` in the compose file), `label`, and optionally `help`, `default`, `required`, `secret`, and `generate: <length>` to fill an empty value with a random string (up to 128 characters) |
| `notes` | Shown after deploying |
| `compose` | The compose file, if there is no `compose.yaml` next to `app.yaml`. At most 256 KB |

The compose file follows the same rules as any [compose import](/features/compose-and-projects#what-carries-over).

## Labels for health and backups

Apps say how Cloudify should check them and back them up with labels on their services. Any compose file can use them, not only catalog apps.

### `cloudify.health`

A health check that Cloudify runs from the server, so the image needs no extra tools. It replaces the service's own `healthcheck`.

```yaml
labels:
  cloudify.health: "http:3000/api/health grace=120"
```

| Value | Check |
|---|---|
| `http:PORT/PATH` | An HTTP request to the path must succeed |
| `tcp:PORT` | The port must accept connections |
| `cmd:COMMAND` | The command runs in the pod and must exit with 0 |

After `http:` or `tcp:` you can add `grace=SECONDS` (time after a start before failures count), `interval=SECONDS` and `failures=N` (failed checks in a row before the pod counts as unhealthy). See [Health and monitoring](/features/health-and-monitoring).

### `cloudify.backup.*`

| Label | Meaning |
|---|---|
| `cloudify.backup.kind` | How to back up the service: `postgres`, `mysql`, `mariadb`, `mongo`, `redis` or `minecraft` for a consistent dump or save, or `files` to copy the files only |
| `cloudify.backup.skip` | Volumes to leave out, comma-separated (caches, thumbnails) |
| `cloudify.backup.pre` | A command run in the pod before the file backup |
| `cloudify.backup.post` | A command run in the pod after it |

Without `cloudify.backup.kind`, Cloudify guesses from the image name (for example `postgres` or `mariadb`). The label wins over the guess. The built-in Immich app uses the labels like this:

```yaml
services:
  immich-server:
    labels:
      cloudify.health: "http:2283/api/server/ping grace=300"
  immich-machine-learning:
    labels:
      cloudify.backup.skip: model-cache
  database:
    labels:
      cloudify.backup.kind: postgres
```

How backups work is on [Backups](/features/backups).
