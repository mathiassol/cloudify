# cloudify nodes

Servers in the cluster

Also: `servers`

## cloudify nodes add

Print a command (or a provider setup script) that adds a new server

```sh
cloudify nodes add [flags]
```

Examples:

```sh
cloudify nodes add                                  # one-time command, valid 1 hour
cloudify nodes add --script --name hetzner --servers 5 --days 30 > setup.sh
cloudify nodes add --script --approve               # each server waits for approval
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--approve` |  | each server waits for approval (cloudify nodes approve &lt;id&gt;) |
| `--days` | `7` | days the setup script stays valid (max 90) |
| `--name` |  | name for the setup script |
| `--script` |  | print a setup script for a hosting provider's custom script / cloud-init field |
| `--servers` | `5` | how many servers may use it (-1 = no limit) |

## cloudify nodes approve

Approve a server waiting to join

```sh
cloudify nodes approve <id>
```

## cloudify nodes cordon

Stop placing new pods on a server (running pods stay)

```sh
cloudify nodes cordon <server>
```

## cloudify nodes deny

Deny a server waiting to join

```sh
cloudify nodes deny <id>
```

## cloudify nodes drain

Move every pod off a server (and cordon it)

```sh
cloudify nodes drain <server> [flags]
```

```text
The server is cordoned, then its pods move one group at a time to the server with the most free memory.
Afterwards it is safe to update, resize or remove it. Undo the cordon with: cloudify nodes uncordon <server>
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--dry-run` |  | only show where each pod would go |
| `--wait` | `true` | wait until the server is empty |

## cloudify nodes label

Set or remove server labels (pods can require them with --needs-label)

```sh
cloudify nodes label <server> [KEY=VALUE...] [flags]
```

Examples:

```sh
cloudify nodes label server2 disk=ssd gpu=nvidia
cloudify nodes label server2 --rm gpu
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--rm` |  | remove this label (repeatable) |

## cloudify nodes ls

List servers

```sh
cloudify nodes ls
```

## cloudify nodes pending

Servers waiting for approval to join

```sh
cloudify nodes pending
```

## cloudify nodes rm

Remove a server from the cluster (e.g. one that is gone for good)

```sh
cloudify nodes rm <server> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--force` |  | remove even if the server is online |

## cloudify nodes scripts

List provider setup scripts

```sh
cloudify nodes scripts
```

### cloudify nodes scripts revoke

Revoke a setup script (servers that already joined stay)

```sh
cloudify nodes scripts revoke <id>
```

## cloudify nodes uncordon

Place new pods on a server again

```sh
cloudify nodes uncordon <server>
```

