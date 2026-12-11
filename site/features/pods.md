# Pods

A pod is one running app: a container, a gVisor sandbox or a virtual machine, with its own address, volumes, logs and settings. This page shows how to create a pod, what each setting does, and how to change, stop and delete it.

## Create a pod

### In the console

1. Open **Deploy**.
2. Pick a template (for example **Minecraft Java server**, **Static website** or **PostgreSQL**), or one of the cards at the end:
   - **App catalog**: ready-made apps such as Nextcloud or Vaultwarden. See [App catalog](/features/catalog).
   - **Docker Compose**: paste a compose file. See [Compose and projects](/features/compose-and-projects).
   - **Custom pod**: set the image, isolation, ports, volumes and environment yourself.
3. Fill in the form and deploy. The pod opens on its own page while the server pulls the image and starts it.

A template asks a few questions and shows a **Summary** of what it will create (image, isolation, memory, ports, persistent data and generated secrets). Under **Rendered pod spec** you can see the exact pod it creates.

### With the CLI

`cloudify pods create` makes a pod from any image:

```sh
cloudify pods create web --image nginx:alpine -p 80 -v /usr/share/nginx/html
cloudify pods create box --image ubuntu:24.04 --command "sleep infinity" -v /root
cloudify pods create vm1 --isolation vm --image ubuntu-24.04 --cpu 2 --memory 4096 --disk 40
```

`cloudify deploy` starts a template instead, and can publish an endpoint in the same step:

```sh
cloudify templates ls
cloudify templates show minecraft-java
cloudify deploy minecraft-java --name mc --set type=PAPER --set memory=4G \
  --endpoint mc.example.dev:tcp:25565 --wait
```

Add `--dry-run` to `cloudify deploy` to see the pod it would create without creating it.

Follow a new pod until it runs:

```sh
cloudify pods wait web
cloudify pods ls
cloudify pods get web
```

::: tip Pod names
Names are DNS labels: lowercase letters, digits and `-`, at most 63 characters. The name is used in addresses and in permissions (`pod:web`), and you cannot change it later.
:::

## Settings

### Image

Any OCI image works: `nginx:alpine`, `ghcr.io/owner/app:1.2`, `postgres:17`. Private images need a [registry login](/features/registries). For a VM, the image is an OS name such as `ubuntu-24.04` (see [VMs and sandboxes](/features/vms-and-sandboxes)).

### Isolation

Choose **Container** (runc), **Sandbox** (gVisor) or **Virtual machine** (KVM) when you create the pod. You cannot change it afterwards. [VMs and sandboxes](/features/vms-and-sandboxes) explains when to use which.

### Ports

Ports are the ports the app listens on inside the pod, TCP or UDP. Declaring a port does not publish it on the internet. To make it reachable, add an endpoint in the pod's **Endpoints** tab (see [Domains and endpoints](/features/domains-and-endpoints)), or reach it privately with [`cloudify forward`](/features/files-terminal-ssh#reach-a-pod-port-from-your-computer).

```sh
cloudify pods create mc --image itzg/minecraft-server -p 25565 -p 24454/udp
```

Without a protocol, a port is TCP.

### Volumes

Volumes are folders that survive restarts, updates and moves. In a container or sandbox, **everything outside a volume is reset when the pod is recreated**, which happens on every restart and every change of settings. (A VM keeps everything on its own disk instead.)

- `-v /data` creates a volume named after its path (`data`).
- `-v world:/data` gives it the name `world`.
- Paths must be absolute and cannot be `/`.

Volumes live on the server that runs the pod. [Backups](/features/backups) and snapshots copy them elsewhere.

### Environment variables

```sh
cloudify pods create api --image ghcr.io/me/api:1 -e NODE_ENV=production -e PORT=3000
```

In the console, use the **Environment** section. Pods in a project also get the project's shared variables, and a pod's own variables win. Passwords and keys belong in [secrets](/features/secrets-and-variables), not in plain variables: anyone who can view the pod can read its variables.

### Resources

| Setting | Console | CLI | Default |
|---|---|---|---|
| CPU cores | **CPU cores** | `--cpu 1.5` | Containers share all cores fairly; VMs get 2 |
| Memory | **Memory (MB)** | `--memory 2048` | Containers have no cap; VMs get 2048 MB |
| Disk | **Disk budget (GB)** (containers), **Disk (GB)** (VMs) | `--disk 40` (VMs) | VMs get 20 GB |

For a container, the disk budget is watched, not enforced: you are told when the volumes reach 90%, and the pod keeps running.

If an admin set quotas (**Settings → Quotas**), a pod that would go over them is refused.

### Command, working directory and restart policy

These are under **Advanced** in the console form.

- **Command** replaces the image's default command. With the CLI, `--command "node server.js"` runs through `/bin/sh -c`.
- **Working directory**: `--workdir /app`.
- **Restart policy** (**When it stops**): **Always restart** (`always`, the default), **Restart on failure** (`on-failure`) or **Leave stopped** (`never`).

```sh
cloudify pods create worker --image python:3.13-slim --command "python worker.py" --workdir /app --restart on-failure
```

### Secrets

Secrets come from the Secrets page and arrive as an environment variable, a file in `/run/cloudify/secrets`, or both:

```sh
cloudify pods create api --image ghcr.io/me/api:1 --secret DB_PASSWORD --secret STRIPE_KEY:STRIPE_API_KEY
```

`--secret NAME` sets the variable `NAME`; `NAME:ENV` uses another variable name. See [Secrets and variables](/features/secrets-and-variables).

### Health check

A health check tells Cloudify whether the app works and restarts it when it stops answering:

```sh
cloudify pods create web --image nginx:alpine -p 80 --health http:80/
cloudify pods health web tcp:80
```

See [Health and monitoring](/features/health-and-monitoring).

### Other options

- `--description` adds a note shown in the console.
- `--project shop --env-name staging --alias db` puts the pod in a project. See [Compose and projects](/features/compose-and-projects).
- `--replicas`, `--needs-label`, `--spread` and `--pin` control copies and placement. See [High availability](/features/high-availability).
- `--cluster-service` makes the pod reachable from every pod and server as `<name>.cluster.internal`. See [Networking](/features/networking).
- `--console` and `--query` are for game servers. See [Game servers](/features/game-servers).
- `--privileged`, `--device`, `--gpus` and the other advanced flags weaken isolation and need a separate permission. See [Advanced container options](/features/advanced-options).
- `--no-start` creates the pod without starting it.

### A spec file

For many settings, write them in a file and pass it with `-f` (YAML or JSON; `-f -` reads stdin). Flags you add on the command line override the file.

```yaml
# web.yaml
image: nginx:alpine
ports:
  - port: 80
volumes:
  - name: html
    path: /usr/share/nginx/html
env:
  TZ: Europe/Oslo
memoryMB: 256
restart: always
```

```sh
cloudify pods create web -f web.yaml
```

## Choose a server

With one server there is nothing to choose. With more:

- **Automatic** (the default) picks the online server with the most free memory that supports the pod's isolation. Servers that are cordoned or offline are skipped. "Free" counts the memory limits of the pods already there, so pods without a memory limit count as zero.
- To choose yourself, pick the server under **Server** (custom pods) or **Run on** (templates), or pass `--node` with a server name or id.

A pod that shares a volume with another pod always runs on that pod's server. You cannot change a pod's server by editing it. To move a pod later, use **Move to another server…** in the pod's **More actions** menu or `cloudify pods move` (see [High availability](/features/high-availability)).

## Start, stop and restart

Use the **Start**, **Stop** and **Restart** buttons at the top of the pod's page, or:

```sh
cloudify pods stop web
cloudify pods start web
cloudify pods restart web
```

For containers and sandboxes, a restart recreates the pod: files outside volumes are reset. A VM keeps its disk. A stopped pod stays stopped until you start it.

You need **Manage pods** (`pods.manage`) or **Start and stop** (`pods.power`) on the pod. The second one lets someone start and stop a pod without changing its settings.

## Logs and usage

The **Logs** tab shows the pod's console output live, and **Search history** searches what is stored. From the CLI:

```sh
cloudify logs web -f                         # follow live output
cloudify logs web --grep error --since 7d     # search the stored history
cloudify logs web --all --since 30d > web.log # everything kept, with times
cloudify pods stats web                       # CPU and memory now
```

The **Overview** tab shows live CPU and memory while the pod runs. History, log retention and alerts are on [Health and monitoring](/features/health-and-monitoring).

## Change a pod

### In the console

Open the pod's **Settings** tab.

- A pod deployed from a template shows the template's questions. Changing them renders the pod again from the template.
- **Edit pod spec** opens the full form for anything the template does not cover.

Saving with **Save and restart** recreates the pod, so it restarts. Files in volumes are kept.

### With the CLI

`cloudify pods edit` takes the same flags as `create`:

```sh
cloudify pods edit web --image nginx:1.27
cloudify pods edit mc -e MEMORY=6G --memory 7168
cloudify pods edit api -e OLD_SETTING=      # an empty value removes the variable
```

::: warning Lists are replaced
`-e` adds to the variables the pod already has. But `-v`, `-p` and `--secret` replace the whole list: list every volume, port or secret the pod should keep.
:::

A change that affects the running app restarts the pod. A new description does not. You cannot change a pod's name or isolation.

## Delete a pod

In the console, open the pod's **More actions** menu, choose **Delete pod** and type the pod's name to confirm.

```sh
cloudify pods rm web
```

The CLI asks first; add `--yes` to skip the question in scripts.

::: warning
Deleting a pod stops it and deletes its volumes (or a VM's disk) and everything in them from the server. Its pod-scoped secrets and scheduled tasks go too. This cannot be undone. Off-site [backups](/features/backups) you made earlier are kept.
:::

If other pods use one of the pod's volumes, delete those pods first. Copies of a pod (`--replicas`) are deleted with it.

## Permissions

| What | Permission |
|---|---|
| See pods, status and stats | View pods (`pods.view`) |
| Create pods | Create pods (`pods.create`) |
| Change settings, start, stop | Manage pods (`pods.manage`) |
| Only start, stop and restart | Start and stop (`pods.power`) |
| Delete pods and their data | Delete pods (`pods.delete`) |
| Read logs | Read logs (`pods.logs`) |

Terminal, files and SSH have their own permissions: see [Files, terminal and SSH](/features/files-terminal-ssh). How to give them to people is on [Users and permissions](/features/users-and-permissions).
