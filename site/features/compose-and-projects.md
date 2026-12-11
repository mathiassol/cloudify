# Compose and projects

A project groups pods that belong together, such as an app and its database. Each project has environments (production, staging, ...), shared variables, and a private network per environment where pods find each other by name. A Docker Compose file becomes a project: every service turns into a pod.

## Projects

### Create a project

In the console, open **Projects** and click **New project**. Give it a name (lowercase letters, digits and `-`) and, if you like, tick **Also create a staging environment**.

```sh
cloudify projects create shop --description "Web shop"
cloudify projects create shop --env production --env staging
```

A new project has one environment, `production`, unless you name others.

### Put pods in a project

Choose the project when you create a pod (console form), or with the CLI:

```sh
cloudify pods create db --image postgres:17 -v /var/lib/postgresql/data \
  --project shop --alias db --secret POSTGRES_PASSWORD
cloudify pods create api --image ghcr.io/me/api:1 -p 3000 --project shop
```

`--env-name staging` puts the pod in another environment (the default is `production`). A pod on the server's own network ([host network](/features/advanced-options)) cannot join a project.

### See and control a project

```sh
cloudify projects ls
cloudify projects show shop
cloudify projects restart shop               # every pod you may manage
cloudify projects stop shop --env staging    # one environment only
```

The project's page in the console shows each environment's pods, the ports its compose file publishes, notes from the compose import, and the shared variables.

## Private networks and names

Each environment of a project is its own private network:

- Pods in the same environment reach each other by name. A pod answers to its pod name and its aliases, and to `<name>.<project>.internal`. In project `shop`, the database above is `db` or `db.shop.internal`.
- Pods outside the environment cannot reach them, except through [endpoints](/features/domains-and-endpoints). Staging cannot talk to production.
- Pods outside any project are isolated from each other.

This works across servers: pods of one environment can run on different servers and still reach each other over the cluster's encrypted mesh. More on this in [Networking](/features/networking).

Aliases come from `--alias` (repeatable), or from service names, `container_name`, `hostname` and network aliases in a compose file.

## Shared variables

Shared variables are environment variables every pod of the project gets. A pod's own variables win over them.

In the console, use **Shared variables** on the project's page and choose the **Scope**: **All environments** or one environment.

```sh
cloudify projects set shop DATABASE_URL=postgres://db/shop
cloudify projects set shop LOG_LEVEL=debug --env staging
cloudify projects set shop LOG_LEVEL --unset --env staging
```

The pods restart to pick up the change. A value set for one environment wins over the same name set for all environments.

Shared variables are plain text, visible to everyone who can see the project. Put passwords in [project-scoped secrets](/features/secrets-and-variables) instead.

## Environments

Add an environment from the project's menu (**Add environment…**) or the CLI. You can copy another environment's pods (same images and settings, and the shared variables come along), and optionally their data:

```sh
cloudify projects env add shop staging
cloudify projects env add shop staging --from production
cloudify projects env add shop staging --from production --with-data
```

With **Copy the data too** (`--with-data`), each copy gets a snapshot of its original's volumes and runs on the same server. The original keeps running; each pod pauses for a moment while its data is read. Without it, the copies start with empty volumes.

Copied pods are named after the original with the environment added, for example `api-staging`.

Remove an environment:

```sh
cloudify projects env rm shop staging                 # refused while it has pods
cloudify projects env rm shop staging --delete-pods   # also deletes its pods and their data
```

## Delete a project

Use **Delete project…** in the project's menu, or:

```sh
cloudify projects rm shop                  # refused while it has pods
cloudify projects rm shop --delete-pods    # deletes every pod and its data too
```

::: warning
Project-scoped secrets are not deleted with the project yet. Remove them on the Secrets page or with `cloudify secrets rm`.
:::

Who may use a project, and how to give people access to one, is on [Users and permissions](/features/users-and-permissions). To keep a project in a file or in Git, see [Config as code](/features/config-as-code).

## Docker Compose

Most self-hosted apps ship a `compose.yaml`. Cloudify reads it and turns each service into a pod in a project environment. Nothing is changed until you have seen the plan.

### In the console

1. Open **Deploy** and choose **Docker Compose** (or **Projects → From a compose file**).
2. Set the **Project** name. Pods are named `<project>-<service>`, plus the environment name for environments other than production.
3. Paste the file under **Compose file**. If it uses `${VARIABLES}`, paste your `.env` under **.env file**. Add files it refers to (an `env_file`, config files mounted with `./path`, secrets) under **Other files**.
4. Click **Check**. Cloudify shows what will happen, **Values to fill in** for variables that have no value (passwords can be generated), **Things Cloudify does differently**, and **Notes per service**.
5. Click **Deploy**.

To change a running stack, open the project and click **Update compose file**.

### With the CLI

Run it in the folder with the compose file. The CLI sends the `.env` file, `env_file`s, secret and config files and bind-mounted files along with it.

```sh
cloudify compose preview                           # show the plan, change nothing
cloudify compose up                                # compose.yaml in this folder
cloudify compose up -f immich/docker-compose.yml -p photos
cloudify compose up --env-name staging --var DB_PASSWORD=...
```

| Flag | Meaning |
|---|---|
| `-f`, `--file` | Compose file (default `compose.yaml`) |
| `-p`, `--project` | Project name (default: the file's `name:` or its folder) |
| `--env-name` | Environment (default `production`) |
| `--var KEY=VALUE` | Set a `${VARIABLE}` (repeatable) |
| `--node` | Server for new pods (default: automatic) |
| `--remove-missing` | `up` only: delete pods of services that are no longer in the file |

When a variable is missing and you run in a terminal, the CLI asks for it. For a password-like variable, leaving it empty generates a random value. Values you give or generate are stored sealed with the stack.

Running `compose up` again with a changed file updates the stack: new services are created, changed ones updated, and only pods whose settings changed restart. Pods start in dependency order.

```sh
cloudify compose ls
cloudify compose show shop
cloudify compose down shop                  # forget the stack, keep its pods
cloudify compose down shop --delete-pods    # also delete the pods and their data
```

### What carries over

| Compose | In Cloudify |
|---|---|
| `image` | The pod's image |
| `build` | Ignored when `image` is also set. A service with only `build:` needs a [Git deploy](/features/git-deploys), which builds it |
| Service name, `container_name`, `hostname`, network `aliases` | Names other pods use to reach it |
| `entrypoint`, `command`, `user`, `working_dir` | Same |
| `environment`, `env_file`, `${VARIABLES}`, `.env` | Environment variables |
| `ports` | Ports of the pod; published ones become suggested [endpoints](/features/domains-and-endpoints) (HTTP for common web ports) |
| `expose` | Ports of the pod |
| Named and anonymous volumes | Volumes. A named volume used by several services is shared, and those pods run on the same server |
| `volumes_from` | Shares the other service's named volumes |
| Bind-mounted file (`./nginx.conf:/etc/nginx/nginx.conf`) | A file in the pod, if the file came along |
| Bind-mounted folder (`./data:/data`) | Its files mounted read-only if they came along (Git deploys), else an empty volume you fill in the Files tab |
| `tmpfs` | A normal folder |
| `secrets`, `configs` | Files in the pod: a secret at `/run/secrets/<name>`, a config at `/<name>`, unless `target` says otherwise |
| `healthcheck` | A command [health check](/features/health-and-monitoring) with its interval, timeout, retries and start period |
| `depends_on` with `service_started`, `service_healthy`, `service_completed_successfully` | Start order |
| `restart` | `no` becomes **Leave stopped**, `on-failure` becomes **Restart on failure**, anything else (or nothing) **Always restart**. One-shot jobs other services wait for are left stopped |
| `deploy.resources.limits`, `cpus`, `mem_limit` | CPU and memory limits |
| `deploy.replicas`, `scale` | Copies spread over the servers (see [High availability](/features/high-availability)) |
| `shm_size` | Size of `/dev/shm` |
| `labels` | Pod labels; `cloudify.health` and `cloudify.backup.*` are read by Cloudify (see [App catalog](/features/catalog#labels-for-health-and-backups)) |
| `privileged`, `cap_add`, `cap_drop`, `devices`, `gpus`, `sysctls`, `ulimits`, `extra_hosts`, `read_only`, `init`, `network_mode: host` | [Advanced container options](/features/advanced-options), which need their own permission |

Services become container pods. Each pod is isolated from the server: it cannot see the server's files.

### What does not carry over

The plan lists each of these, so nothing is dropped silently.

- **Host paths** outside the compose folder (`/srv/data:/data`) are not mounted. They become empty volumes.
- **The Docker socket** (`/var/run/docker.sock`) is not available. Services that manage other containers will not work.
- **`/etc/localtime` and `/etc/timezone`** are not mounted. Set the `TZ` variable instead, for example `TZ=Europe/Oslo`.
- **Sharing another service's network** (`network_mode: service:...` or `container:...`) is not supported. The service gets its own address.
- **`security_opt`, `pid: host` and `ipc: host`** are ignored.
- **`extra_hosts` with `host-gateway`** is left out, because the server's address differs per server.
- **Single GPUs**: a service that asks for some GPUs gets all NVIDIA GPUs.
- **Copies** are limited: a service that uses the server's network, or shares a volume with another service, runs one copy. At most 20 copies.
- Services in one environment share one network. Separate compose networks are not kept apart.

Compose stacks imported from Coolify, Dokploy, CapRover and Portainer also go through the compose import. See [Migrate](/features/migrate).
