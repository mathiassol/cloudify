# cloudify backups

Off-site backups: destinations, per-pod plans, restores

Also: `backup`

## cloudify backups destinations

Where backups are stored

Also: `dest`, `destination`

### cloudify backups destinations add

Add a destination (S3-compatible storage, SFTP or a local folder)

```sh
cloudify backups destinations add <name> [flags]
```

Examples:

```sh
cloudify backups destinations add b2 --type s3 --endpoint https://s3.eu-central-003.backblazeb2.com --bucket my-backups --access-key KEY --secret-key -
cloudify backups destinations add r2 --type s3 --endpoint https://<account>.r2.cloudflarestorage.com --bucket cloudify --access-key KEY --secret-key -
cloudify backups destinations add box --type sftp --host u123.your-storagebox.de --port 23 --user u123
cloudify backups destinations add nas --type local --path /mnt/nas/cloudify
# Reconnect to existing backups (e.g. after rebuilding the cluster):
cloudify backups destinations add b2 --type s3 ... --recovery-key -
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--access-key` |  | S3 access key id |
| `--bucket` |  | S3 bucket |
| `--endpoint` |  | S3 endpoint URL (default AWS) |
| `--host` |  | SFTP host |
| `--path` |  | folder (S3 prefix, SFTP folder or local folder) |
| `--port` |  | SFTP port (default 22) |
| `--recovery-key` |  | recovery key of existing backups at this location (- to type it) |
| `--region` |  | S3 region (if the provider needs one) |
| `--secret-key` |  | S3 secret key (- to type it) |
| `--type` |  | s3 \| sftp \| local |
| `--user` |  | SFTP user |

### cloudify backups destinations check

Test a destination and verify the stored data

```sh
cloudify backups destinations check <name>
```

### cloudify backups destinations key

Show the recovery key (needed to reach the backups without this cluster)

```sh
cloudify backups destinations key <name>
```

### cloudify backups destinations ls

List destinations

```sh
cloudify backups destinations ls
```

### cloudify backups destinations rm

Remove a destination (the stored backups are kept)

```sh
cloudify backups destinations rm <name> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--force` |  | also remove the plans that use it |

## cloudify backups disable

Stop backing up a pod (its backups are kept)

```sh
cloudify backups disable <pod>
```

## cloudify backups enable

Back up a pod on a schedule (or change its plan)

```sh
cloudify backups enable <pod> [flags]
```

Examples:

```sh
cloudify backups enable db --to b2                     # daily at 03:00 UTC, database dump detected
cloudify backups enable mc --to box --every 6h --keep-daily 14
cloudify backups enable app --to b2 --mode stop        # stop the pod briefly for a consistent copy
cloudify backups enable app --to b2 --pre 'php artisan down' --post 'php artisan up'
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--dumps` | `auto` | auto (database dumps for known images) or off |
| `--every` | `daily` | how often: 1h-24h, daily or weekly |
| `--hour` | `3` | hour of day (UTC) for daily and weekly backups |
| `--keep-daily` | `7` | keep one backup per day for N days |
| `--keep-last` | `3` | keep the newest N backups |
| `--keep-monthly` | `6` | keep one backup per month for N months |
| `--keep-weekly` | `4` | keep one backup per week for N weeks |
| `--mode` | `live` | live (pod keeps running) or stop (stopped during the backup) |
| `--no-point-in-time` |  | stop keeping the change log |
| `--no-verify` |  | do not test-restore weekly |
| `--point-in-time` |  | keep the database's change log between backups, to restore to any moment (PostgreSQL, MySQL, MariaDB) |
| `--post` |  | command to run in the pod after the backup |
| `--pre` |  | command to run in the pod before the backup |
| `--to` |  | destination name |
| `--verify` |  | test-restore the latest backup weekly (default for new plans) |
| `--window-days` |  | how many days back point-in-time restore reaches (default 7) |

## cloudify backups history

Recent backups, restores and test restores

```sh
cloudify backups history [pod]
```

## cloudify backups ls

Backup plans and their latest results

```sh
cloudify backups ls
```

## cloudify backups restore

Restore a pod from a backup (in place, on another server, or as a new pod)

```sh
cloudify backups restore <pod> [flags]
```

Examples:

```sh
cloudify backups restore db                       # latest backup, in place
cloudify backups restore db --snapshot 4f2a9c1e --as db-copy
cloudify backups restore mc --node Netcup#1       # move it to another server
cloudify backups restore web --from b2            # a pod that no longer exists (e.g. on a new cluster)
cloudify backups restore db --to-time "10m ago"   # a database as it was ten minutes ago
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--as` |  | restore into a new pod with this name |
| `--from` |  | destination to restore from (default: the pod's plan) |
| `--node` |  | server to restore onto (default: the pod's server) |
| `--snapshot` |  | backup id (default: the latest) |
| `--to-time` |  | restore a database to this moment: RFC 3339 (2026-12-07T15:04:00Z), "15:04" today, or "10m ago" (needs --point-in-time on the plan) |
| `-w`, `--wait` | `true` | wait until it finishes |

## cloudify backups run

Back up a pod now

```sh
cloudify backups run <pod> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-w`, `--wait` |  | wait until it finishes |

## cloudify backups snapshots

List stored backups (of one pod, or everything at a destination)

```sh
cloudify backups snapshots [pod] [flags]
```

Also: `list`

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--from` |  | destination (lists every pod's backups there) |

## cloudify backups verify

Test-restore the latest backup into a scratch folder

```sh
cloudify backups verify <pod> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-w`, `--wait` | `true` | wait until it finishes |

