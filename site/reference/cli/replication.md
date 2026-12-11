# cloudify replication

Continuous copies of pod volumes on another server, and failover

```text
A replicated pod's volumes are copied to another server every few minutes (only changes travel; the pod is paused
for a moment at the end of each copy so it is consistent). If the pod's server dies, start it from the copy
(cloudify replication promote), or turn on failover to have that happen on its own.
```

Also: `replicas`

## cloudify replication ls

Pods with replication on

```sh
cloudify replication ls
```

## cloudify replication promote

Start a pod from its copy on the other server (when its own server is gone)

```sh
cloudify replication promote <pod> [flags]
```

```text
The pod starts on the server holding its copy, with the data of the last copy. Changes after it are lost.
Refused while the pod's own server is online (move the pod instead), unless --force.
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--force` |  | even if the pod's server is online (its copy there is abandoned) |

## cloudify replication set

Turn replication on (or off) for a pod

```sh
cloudify replication set <pod> [flags]
```

Examples:

```sh
cloudify replication set db                      # copy every 5 minutes to the best other server
cloudify replication set db --to server2 --every 2 --failover
cloudify replication set db --off
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--every` |  | minutes between copies (default 5) |
| `--failover` |  | start the pod from its copy on its own when its server is gone |
| `--off` |  | turn replication off (and drop the copy) |
| `--to` |  | server to hold the copy (default: the online server with the most free disk) |

## cloudify replication sync

Copy a pod's changes now

```sh
cloudify replication sync <pod>
```

