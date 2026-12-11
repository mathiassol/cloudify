# cloudify pods

Manage pods

Also: `pod`, `p`

## cloudify pods create

Create a pod from an image (see also: cloudify deploy)

```sh
cloudify pods create <name> [flags]
```

Examples:

```sh
cloudify pods create web --image nginx:alpine -p 80 -v /usr/share/nginx/html
cloudify pods create box --image ubuntu:24.04 --command "sleep infinity" -v /root
cloudify pods create vm1 --isolation vm --image ubuntu-24.04 --cpu 2 --memory 4096 --disk 40
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--add-host` |  | advanced: /etc/hosts entry NAME:IP (repeatable) |
| `--alias` |  | name other pods in the project use for this one, e.g. db (repeatable) |
| `--cap-add` |  | advanced: add a Linux capability, e.g. NET_ADMIN (repeatable) |
| `--cap-drop` |  | advanced: drop a Linux capability, or ALL (repeatable) |
| `--cluster-service` |  | reachable from every pod and server as &lt;name&gt;.cluster.internal (e.g. a registry) |
| `--command` |  | command to run (shell string, runs via /bin/sh -c) |
| `--console` |  | game servers: commands can be typed into the program (cloudify console) |
| `--cpu` |  | CPU cores limit |
| `--description` |  | description |
| `--device` |  | advanced: host device, e.g. /dev/dri or /dev/ttyUSB0:/dev/ttyACM0 (repeatable) |
| `--disk` |  | disk size in GB (VMs) |
| `-e`, `--env` |  | environment KEY=VALUE (repeatable) |
| `--env-name` |  | project environment (default production) |
| `-f`, `--file` |  | pod spec YAML/JSON file ('-' for stdin) |
| `--gpus` |  | advanced: nvidia to give it all NVIDIA GPUs (needs the NVIDIA container toolkit) |
| `--health` |  | health check: http:PORT/PATH, tcp:PORT, cmd:COMMAND or off (see: cloudify pods health) |
| `--host-network` |  | advanced: use the server's network instead of a private one |
| `--image` |  | container image (or OS image for VMs: ubuntu-24.04, debian-12, …) |
| `--init` |  | advanced: run an init as process 1 that reaps zombie processes |
| `--isolation` |  | container \| sandbox (gVisor) \| vm (KVM) |
| `--memory` |  | memory limit in MB |
| `--needs-label` |  | run only on servers with this label KEY=VALUE (repeatable; set labels with cloudify nodes label) |
| `--no-start` |  | create without starting |
| `--node` |  | node name or id (default: auto) |
| `--pin` |  | keep the pod on its server: draining and failover leave it there |
| `-p`, `--port` |  | port the app listens on, e.g. 8080 or 25565/tcp or 24454/udp (repeatable) |
| `--privileged` |  | advanced: every capability and all host devices |
| `--project` |  | project to put the pod in (its pods reach each other by name) |
| `--query` |  | game servers: ask for players with PROTOCOL:PORT, e.g. minecraft:25565 or source:27015 ('off' removes it) |
| `--read-only` |  | advanced: read-only root filesystem (volumes stay writable) |
| `--replicas` |  | run this many copies spread over the servers (each with its own volumes; endpoints balance over them) |
| `--restart` |  | always \| on-failure \| never |
| `--seccomp-unconfined` |  | advanced: no seccomp filter (for apps that need system calls Docker's default profile blocks) |
| `--secret` |  | inject secret NAME[:ENV] (repeatable) |
| `--spread` |  | spread group: pods of the same group prefer different servers |
| `--sysctl` |  | advanced: kernel setting KEY=VALUE, e.g. net.core.somaxconn=1024 (repeatable) |
| `--ulimit` |  | advanced: resource limit NAME=SOFT[:HARD], e.g. nofile=4096:8192 (repeatable) |
| `-v`, `--volume` |  | persistent volume name:/path or /path (repeatable) |
| `--workdir` |  | working directory |

## cloudify pods edit

Change a pod's spec (restarts it)

```sh
cloudify pods edit <pod> [flags]
```

Examples:

```sh
cloudify pods edit mc -e MEMORY=6G --memory 7168
cloudify pods edit web --image nginx:1.27
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--add-host` |  | advanced: /etc/hosts entry NAME:IP (repeatable) |
| `--alias` |  | name other pods in the project use for this one, e.g. db (repeatable) |
| `--cap-add` |  | advanced: add a Linux capability, e.g. NET_ADMIN (repeatable) |
| `--cap-drop` |  | advanced: drop a Linux capability, or ALL (repeatable) |
| `--cluster-service` |  | reachable from every pod and server as &lt;name&gt;.cluster.internal (e.g. a registry) |
| `--command` |  | command to run (shell string, runs via /bin/sh -c) |
| `--console` |  | game servers: commands can be typed into the program (cloudify console) |
| `--cpu` |  | CPU cores limit |
| `--description` |  | description |
| `--device` |  | advanced: host device, e.g. /dev/dri or /dev/ttyUSB0:/dev/ttyACM0 (repeatable) |
| `--disk` |  | disk size in GB (VMs) |
| `-e`, `--env` |  | environment KEY=VALUE (repeatable) |
| `--env-name` |  | project environment (default production) |
| `-f`, `--file` |  | pod spec YAML/JSON file ('-' for stdin) |
| `--gpus` |  | advanced: nvidia to give it all NVIDIA GPUs (needs the NVIDIA container toolkit) |
| `--health` |  | health check: http:PORT/PATH, tcp:PORT, cmd:COMMAND or off (see: cloudify pods health) |
| `--host-network` |  | advanced: use the server's network instead of a private one |
| `--image` |  | container image (or OS image for VMs: ubuntu-24.04, debian-12, …) |
| `--init` |  | advanced: run an init as process 1 that reaps zombie processes |
| `--isolation` |  | container \| sandbox (gVisor) \| vm (KVM) |
| `--memory` |  | memory limit in MB |
| `--needs-label` |  | run only on servers with this label KEY=VALUE (repeatable; set labels with cloudify nodes label) |
| `--no-start` |  | create without starting |
| `--node` |  | node name or id (default: auto) |
| `--pin` |  | keep the pod on its server: draining and failover leave it there |
| `-p`, `--port` |  | port the app listens on, e.g. 8080 or 25565/tcp or 24454/udp (repeatable) |
| `--privileged` |  | advanced: every capability and all host devices |
| `--project` |  | project to put the pod in (its pods reach each other by name) |
| `--query` |  | game servers: ask for players with PROTOCOL:PORT, e.g. minecraft:25565 or source:27015 ('off' removes it) |
| `--read-only` |  | advanced: read-only root filesystem (volumes stay writable) |
| `--replicas` |  | run this many copies spread over the servers (each with its own volumes; endpoints balance over them) |
| `--restart` |  | always \| on-failure \| never |
| `--seccomp-unconfined` |  | advanced: no seccomp filter (for apps that need system calls Docker's default profile blocks) |
| `--secret` |  | inject secret NAME[:ENV] (repeatable) |
| `--spread` |  | spread group: pods of the same group prefer different servers |
| `--sysctl` |  | advanced: kernel setting KEY=VALUE, e.g. net.core.somaxconn=1024 (repeatable) |
| `--ulimit` |  | advanced: resource limit NAME=SOFT[:HARD], e.g. nofile=4096:8192 (repeatable) |
| `-v`, `--volume` |  | persistent volume name:/path or /path (repeatable) |
| `--workdir` |  | working directory |

## cloudify pods get

Show a pod

```sh
cloudify pods get <pod>
```

## cloudify pods health

Show or set a pod's health check (restarts the pod when it stops answering)

```sh
cloudify pods health <pod> [http:PORT/PATH | tcp:PORT | cmd:COMMAND | off] [flags]
```

Examples:

```sh
cloudify pods health web                         # show the check and its state
cloudify pods health web http:8080/healthz
cloudify pods health mc tcp:25565 --grace 300     # slow to start
cloudify pods health db 'cmd:pg_isready -U postgres'
cloudify pods health web off
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--failures` |  | failed checks in a row before the pod is unhealthy (default 3) |
| `--grace` |  | seconds after a start before failures count (default 60) |
| `--interval` |  | seconds between checks (default 15) |
| `--no-restart` |  | only report, do not restart the pod |
| `--timeout` |  | seconds to wait for an answer (default 5) |

## cloudify pods ls

List pods

```sh
cloudify pods ls
```

Also: `list`

## cloudify pods move

Move a pod, with its volumes, logs and metrics, to another server

```sh
cloudify pods move <pod> <server> [flags]
```

```text
The pod stops, its data is copied to the other server, and it starts there. Pods that share volumes with it move along.
Downtime is about the time it takes to copy the data; --dry-run shows how much that is.
```

Examples:

```sh
cloudify pods move db server2 --dry-run
cloudify pods move db server2
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--dry-run` |  | only show what would move and how much data |
| `--wait` | `true` | wait until the move is done |

## cloudify pods restart

Restart a pod

```sh
cloudify pods restart <pod>
```

## cloudify pods rm

Delete a pod and all its data

```sh
cloudify pods rm <pod>
```

Also: `delete`

## cloudify pods start

Start a pod

```sh
cloudify pods start <pod>
```

## cloudify pods stats

Show CPU and memory usage

```sh
cloudify pods stats <pod>
```

## cloudify pods stop

Stop a pod

```sh
cloudify pods stop <pod>
```

## cloudify pods wait

Wait until a pod is running (prints progress)

```sh
cloudify pods wait <pod> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--timeout` | `15m0s` | how long to wait |

