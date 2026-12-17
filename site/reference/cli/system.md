# cloudify system

Cloudify version, updates and rollbacks

Also: `sys`

## cloudify system cancel

Stop a running update before more servers switch

```sh
cloudify system cancel
```

## cloudify system check

Check for new releases now

```sh
cloudify system check
```

## cloudify system recovery-file

Download an encrypted recovery file (owner only): rebuilds the cluster if every server is lost

```sh
cloudify system recovery-file [flags]
```

```text
The recovery file holds the cluster's keys, users, settings, pods and backup
plans, encrypted with a passphrase you choose. Keep it outside Cloudify. To
rebuild the cluster on a fresh server:

  cloudifyd setup --restore cloudify-recovery.cfy

Pod data comes back from off-site backups (cloudify backups restore <pod>).
Cloudify also stores a copy at every backup destination once a day, which
"cloudifyd recover" can use instead.
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-o`, `--output` |  | file to write (default cloudify-recovery-&lt;date&gt;.cfy) |
| `--passphrase-file` |  | read the passphrase from a file |

## cloudify system releases

List every available version (for upgrades and downgrades)

```sh
cloudify system releases
```

## cloudify system rollback

Switch servers back to their previous version (kept on standby, no download)

```sh
cloudify system rollback [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--no-wait` |  | start and return immediately |
| `--node` |  | only these servers |

## cloudify system rotate-keys

Replace the cluster master key (done automatically when a server is removed)

```sh
cloudify system rotate-keys [flags]
```

```text
Generates a new master key, hands it to every server and switches over once
all of them hold it; then re-seals stored secrets with it. Everyone is signed
out once (sessions signed with the old key stop working). Servers that are
offline are waited for; servers on an older version must be updated first.
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--no-wait` |  | start and return immediately |
| `--status` |  | only show the current state |

## cloudify system status

Show versions, available updates and running updates

```sh
cloudify system status
```

## cloudify system update

Update the cluster (latest by default, or any version to downgrade)

```sh
cloudify system update [version] [flags]
```

Examples:

```sh
cloudify system update            # latest release, all servers, one at a time
cloudify system update 0.3.1      # a specific version (also older ones)
cloudify system update --node server2
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--no-wait` |  | start and return immediately |
| `--node` |  | only these servers (name or id; repeatable) |

