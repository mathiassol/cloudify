# cloudify snapshots

Pod snapshots (copied to other servers)

Also: `snap`

## cloudify snapshots ls

List snapshots of a pod

```sh
cloudify snapshots ls <pod>
```

## cloudify snapshots restore

Restore a pod from a snapshot (optionally onto another server)

```sh
cloudify snapshots restore <pod> [flags]
```

Examples:

```sh
cloudify snapshots restore mc                 # latest snapshot, best available server
cloudify snapshots restore mc --node server2
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--node` |  | server to restore onto (default: best available) |
| `--snapshot` |  | snapshot id (default: latest) |

## cloudify snapshots schedule

Enable/disable automatic snapshots

```sh
cloudify snapshots schedule <pod> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--copies` | `1` | copies on other servers |
| `--every` | `24` | interval in hours |
| `--keep` | `7` | snapshots to keep |
| `--off` |  | disable |

## cloudify snapshots take

Take a snapshot now

```sh
cloudify snapshots take <pod>
```

