# High availability

With two or more servers, Cloudify can keep your pods and their data alive when a server goes away. This page covers snapshots and their copies, moving pods, draining a server, continuous replication with automatic failover, running several copies of an app behind one endpoint, placement rules and quotas.

## What happens when a server goes down

The cluster itself has no master, so the console, the API and the other servers keep working when any one server is gone. Your pods are a different matter. What happens to a pod on the lost server depends on what you set up for it:

| The pod has | When its server is gone |
|---|---|
| Nothing configured | It stays down until the server returns. You can [restore a snapshot copy](#snapshots) or a [backup](/features/backups) by hand on another server. |
| Snapshot copies on other servers | Nothing happens on its own. You can restore the latest copy onto another server, losing what changed since that snapshot. |
| Replication without failover | Nothing happens on its own. You can [start it from its copy](#start-from-the-copy-by-hand) with one command, losing at most a few minutes of data. |
| Replication with failover | It starts on the server that holds its copy, on its own, after about 30 seconds plus the time to start. |
| No volumes, with failover on | It starts on the server with the most free memory, on its own. |
| Several copies (`--replicas`) | The endpoint stops sending traffic to the lost copy within seconds. After a minute, the copies on that server start on other servers. |

Only the last three are automatic. Everything else needs you to act.

## Snapshots

A snapshot is a copy of a pod's volumes (and a VM's disk) at one moment. A running VM is paused while its disk is read. A running container keeps running while its volumes are read, so for a database, a [backup with a dump](/features/backups#database-dumps) or [replication](#continuous-replication-and-failover) gives a more reliable copy. Snapshots are kept on the pod's server and copied to other servers, so they survive losing that server.

In the console, use the pod's **Snapshots** tab. From the CLI:

```sh
cloudify snapshots take mc
cloudify snapshots ls mc
cloudify snapshots restore mc                     # latest snapshot, best available server
cloudify snapshots restore mc --node server2      # onto a chosen server
cloudify snapshots restore mc --snapshot <id>
```

Take snapshots on a schedule (**Automatic snapshots** in the Snapshots tab):

```sh
cloudify snapshots schedule mc --every 24 --keep 7 --copies 1
cloudify snapshots schedule mc --off
```

| Flag | Default | Meaning |
|---|---|---|
| `--every` | `24` | Hours between snapshots. |
| `--keep` | `7` | Snapshots to keep. |
| `--copies` | `1` | Copies on other servers. |

When you restore without `--node`, Cloudify prefers an online server that already holds a copy.

Snapshots live on your own servers. For copies that survive losing every server, use [off-site backups](/features/backups).

## Move a pod

Moving a pod stops it, copies its volumes, logs and metrics history to the other server, and starts it there. Pods that share a volume move together. A stopped pod stays stopped. If something fails before the switch, the pod starts again where it was.

In the console, choose **Move to another server…** in the pod's menu. From the CLI:

```sh
cloudify pods move db server2 --dry-run    # what would move and how much data
cloudify pods move db server2
cloudify moves                             # recent moves (--pod to filter)
```

The pod is down while its data is copied, so the time depends on the amount of data. A move that copies while the pod keeps running is not built yet.

## Drain a server

Before maintenance, you can move every pod off a server. Draining first cordons the server (no new pods are placed on it), then moves its pods group by group to the server with the most free memory that can run them. The server keeps running, so it is then safe to update, resize or remove it.

In the console, choose **Move all pods away…** in the server's menu on the **Nodes** page. From the CLI:

```sh
cloudify nodes drain server1 --dry-run     # where each pod would go
cloudify nodes drain server1
cloudify nodes uncordon server1            # allow new pods again afterwards
```

Pinned pods (see [Placement](#placement)) are not moved. To only stop new pods from landing on a server, use `cloudify nodes cordon server1` or **Stop scheduling new pods**.

## Continuous replication and failover

Replication keeps a copy of a pod's volumes on another server and updates it every few minutes. Only the 1 MiB chunks that changed are copied. The pod pauses for a few milliseconds at the end of each copy so the copy is consistent. The server holding the copy also pulls the pod's image ahead of time, so a failover does not wait for a download.

In the console, use the **Copy on another server** panel in the pod's **Snapshots** tab: **Keep a copy on another server**, **Copy on**, **How often** and **Fail over automatically**. From the CLI:

```sh
cloudify replication set db                                  # every 5 minutes, to the online server with the most free disk
cloudify replication set db --to server2 --every 2 --failover
cloudify replication sync db                                 # copy the changes now
cloudify replication ls
cloudify replication set db --off                            # turn off and drop the copy
```

| Flag | Default | Meaning |
|---|---|---|
| `--to` | online server with the most free disk | Server that holds the copy. |
| `--every` | `5` | Minutes between copies (1 to 1440). |
| `--failover` | off | Start the pod from its copy on its own when its server is gone. |

### Automatic failover

With `--failover` on, when the pod's server stops answering for 30 seconds, the pod starts from its copy on the server that holds it. You lose at most the changes since the last copy. A pod without volumes needs no copy: with failover on, it starts on the server with the most free memory.

To make sure a server that is only cut off from the others is not replaced while it keeps running (split brain):

- **Three or more servers:** a majority of servers must agree that the server is gone.
- **Two servers:** Cloudflare acts as the witness. The missing server's relay tunnel must be down too. Without Cloudflare, two servers do not fail over on their own; start the pod from its copy by hand.
- A server that finds itself cut off stops its failover pods first (fencing), before the others act.

In a lab test with three servers, a PostgreSQL pod was back with every row 46 to 51 seconds after its server was switched off.

::: warning Limits
- VM pods cannot be replicated continuously yet. Use snapshots for them.
- Failover is refused for pods that share volumes with other pods.
- Pinned pods cannot have failover on.
- Two-server failover with the Cloudflare witness has not yet been tested against real Cloudflare; the majority rule is verified on three servers.
:::

### Start from the copy by hand

If a pod's server is gone and failover is off, start the pod from its copy:

```sh
cloudify replication promote db
```

`--force` does it even when the pod's server is still online. The copy there is then abandoned.

## Several copies with load balancing

An app without its own state (a web front end, an API) can run as several copies spread over your servers. Endpoints then spread requests over the copies.

```sh
cloudify pods create web --image ghcr.io/example/web:latest --port 8080 --replicas 3
cloudify pods edit web --replicas 2
```

In the console, set **Copies** in the **Resources** section of the pod's settings.

- Each copy is a pod of its own, named `web-r2`, `web-r3` and so on. You change the original; the copies follow.
- Copies are placed on the servers with the fewest copies of that pod first, then the most free memory.
- Endpoints send requests round-robin to copies that are running, pass their health check and run on an online server. A copy that refuses a connection is skipped, so a dead server stops getting traffic within a few seconds.
- Changes reach the copies one at a time. Each must run (and pass its health check) before the next one changes, so a change never takes every copy down.
- When a server has been gone for a minute, its copies start on other servers.
- In a project, copies answer to the original's name, so other pods reach them by that name.
- Compose `deploy.replicas` and `scale` become copies.

::: warning
Every copy has its own volumes. Copies do not share data, so use them for apps that keep their state in a database or other service. UDP endpoints of a pod with copies go to the original only.
:::

### Compose updates without downtime

When you update a [compose stack](/features/compose-and-projects), a service with one copy and no volumes stays reachable: a temporary copy with the old settings serves while the service restarts with the new ones. Services with volumes restart in place.

## Placement

Control where pods run:

```sh
cloudify nodes label server2 disk=ssd gpu=nvidia     # set server labels
cloudify nodes label server2 --rm gpu                # remove one

cloudify pods create db --image postgres:17 -e POSTGRES_PASSWORD=change-me --needs-label disk=ssd
cloudify pods create mc --image itzg/minecraft-server --pin
cloudify pods create web1 --image nginx --spread web
```

- `--needs-label KEY=VALUE` runs the pod only on servers with that label.
- `--pin` keeps the pod on its server. Draining and failover leave it there; moving it by hand still works.
- `--spread GROUP` makes pods of the same group prefer different servers.

In the console, these are in the **Placement** section of the pod's settings, and server labels are under **Labels…** in the server's menu on the **Nodes** page.

## Quotas

Quotas cap what a user creates or what a project holds. Set them in **Settings → Quotas**, or:

```sh
cloudify quotas set user:alice --pods 5 --cpu 4 --memory 8192
cloudify quotas set project:shop --memory 16384 --disk 200
cloudify quotas ls
cloudify quotas rm user:alice
```

| Flag | Caps |
|---|---|
| `--pods` | Number of pods. Copies count. |
| `--cpu` | CPU cores. Pods then need a CPU limit (`--cpu` on the pod). |
| `--memory` | Memory in MB. Pods then need a memory limit (`--memory` on the pod). |
| `--disk` | Disk budget in GB. Pods with volumes then need a disk budget. |

A value of 0 removes that cap. Copies count fully: a pod with three copies uses three times its CPU and memory. A change that would go past a quota is refused.

A container pod's disk budget is set with **Disk budget (GB)** in the **Resources** section of its settings. Disk budgets are watched, not enforced: you get an alert at 90%, and the pod keeps running.
