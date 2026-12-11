# Backups

Off-site backups copy a pod's data to storage outside your servers on a schedule. This page covers destinations, backup plans, database dumps, restoring (in place, on another server or as a new pod), test restores and point-in-time database restore.

Backups are different from [snapshots](/features/high-availability#snapshots). Snapshots are copies kept on your own servers for quick rollbacks and moves. Backups go to separate storage and survive losing every server.

## How backups work

Cloudify uses [restic](https://restic.net) for backups. That means:

- **Encrypted before upload.** Data is encrypted on the server with a key that belongs to the destination, the recovery key. The storage provider sees only encrypted data.
- **Incremental and deduplicated.** After the first backup, only changed data is uploaded.
- **Checked.** Cloudify checks remote destinations once a week and removes old backups that the retention no longer keeps.

Each pod's backup runs on the server that runs the pod. A backup includes the pod's volumes, its settings and its secrets, so a restore on a rebuilt cluster brings everything back. Backups of VM pods include the VM disk; a running VM is paused briefly while it is read.

## Add a destination

A destination is where backups are stored. Add one in **Settings → Backups → Backup destinations**, or with the CLI. There are three types:

| Type | Console | Good for |
|---|---|---|
| `s3` | S3-compatible storage | AWS S3, Backblaze B2, Cloudflare R2, Wasabi, Scaleway, Hetzner Object Storage or your own MinIO |
| `sftp` | SFTP | A Hetzner Storage Box, a NAS, or any server you can reach over SSH |
| `local` | Folder on each server | A mounted disk or network share, such as `/mnt/backups` |

```sh
# S3-compatible storage (the secret key is asked for when you give "-")
cloudify backups destinations add b2 --type s3 \
  --endpoint https://s3.eu-central-003.backblazeb2.com \
  --bucket my-backups --access-key KEY --secret-key -

# Cloudflare R2
cloudify backups destinations add r2 --type s3 \
  --endpoint https://<account>.r2.cloudflarestorage.com \
  --bucket cloudify --access-key KEY --secret-key -

# SFTP, for example a Hetzner Storage Box on port 23
cloudify backups destinations add box --type sftp --host u123.your-storagebox.de --port 23 --user u123

# A folder on each server
cloudify backups destinations add nas --type local --path /mnt/nas/cloudify
```

Notes per type:

- **S3:** leave `--endpoint` empty for AWS. Use `--region` only if your provider needs one. `--path` sets a folder (prefix) in the bucket. Create an access key that is limited to the bucket.
- **SFTP:** Cloudify creates an SSH key for the destination and shows its public key. Add it to the account's authorized keys, then run `cloudify backups destinations check box`. The port defaults to 22.
- **Local folder:** each server writes to its own folder. This protects against mistakes, but not against losing the server, unless the folder is a network share.

Other destination commands:

```sh
cloudify backups destinations ls
cloudify backups destinations check b2    # test the connection and verify the stored data
cloudify backups destinations rm b2       # stored backups are kept; --force also removes plans that use it
```

### Save the recovery key

Every destination has a recovery key. Without it, nobody can read the backups, including you after losing all your servers. Save it somewhere outside Cloudify, for example in a password manager, right after adding the destination:

```sh
cloudify backups destinations key b2
```

In the console, use **Recovery key…** in the destination's menu. Only the owner can see a recovery key, because the key also opens the cluster's recovery file, which holds the cluster's keys.

::: warning
Without the recovery key, the backups cannot be restored on a new cluster. See [Recovery](/features/recovery).
:::

Each destination added by the owner also receives an encrypted copy of the cluster's recovery file once a day. Destinations added by other admins hold pod backups only. With that and the recovery key you can rebuild the whole cluster. See [Recovery](/features/recovery#rebuild-from-a-backup-destination).

## Back up a pod

Turn on backups in the pod's **Backups** tab, or with `cloudify backups enable`:

```sh
cloudify backups enable db --to b2                          # daily at 03:00 UTC
cloudify backups enable mc --to box --every 6h --keep-daily 14
cloudify backups enable app --to b2 --mode stop             # stop the pod during the backup
cloudify backups enable app --to b2 --pre 'php artisan down' --post 'php artisan up'
```

| Flag | Default | Meaning |
|---|---|---|
| `--to` | | Destination name. |
| `--every` | `daily` | `1h` to `24h` in whole hours, `daily`, `weekly` or `hourly`. |
| `--hour` | `3` | Hour of the day (UTC) for daily and weekly backups. |
| `--mode` | `live` | `live` keeps the pod running; `stop` stops it during the backup for a consistent copy. |
| `--dumps` | `auto` | `auto` takes database dumps for known databases; `off` backs up files only. |
| `--pre`, `--post` | | Commands run inside the pod with `/bin/sh` before and after the backup. A failing `--pre` cancels the backup. |
| `--verify`, `--no-verify` | on for new plans | Test-restore the latest backup every week. |
| `--point-in-time`, `--no-point-in-time` | off | See [point-in-time restore](#point-in-time-database-restore). |
| `--window-days` | `7` | How far back point-in-time restore reaches. |

Running `enable` again on a pod changes its plan. The first backup starts within a minute.

Other commands:

```sh
cloudify backups ls                 # plans and their latest results
cloudify backups run db --wait      # back up now
cloudify backups snapshots db       # stored backups of a pod
cloudify backups history db         # recent backups, restores and test restores
cloudify backups disable db         # stop the schedule; stored backups are kept
```

Changing a pod's plan needs `pods.manage` on that pod. Destinations need `settings.manage`.

## Retention

Old backups are removed by retention rules. The defaults keep:

| Flag | Default |
|---|---|
| `--keep-last` | 3 newest backups |
| `--keep-daily` | one per day for 7 days |
| `--keep-weekly` | one per week for 4 weeks |
| `--keep-monthly` | one per month for 6 months |

The newest backup is never removed. Remote destinations free the space of removed backups during the weekly maintenance.

## Database dumps

Copying a running database's files does not give a usable copy. So for known databases, Cloudify takes a dump while the database runs (no downtime) and leaves the database's data folder out of the file backup.

| Database | What Cloudify does |
|---|---|
| PostgreSQL (also PostGIS, TimescaleDB, pgvector images) | `pg_dumpall` of every database |
| MySQL, MariaDB, Percona | A dump of all databases in one transaction |
| MongoDB | `mongodump` |
| Redis, Valkey, KeyDB | `SAVE` before the file backup |
| Minecraft (`itzg/minecraft-server`) | Pauses world saving and flushes the world before the file backup |

Cloudify recognizes these from the image name and uses the same environment variables the official images use (`POSTGRES_USER`, `MYSQL_ROOT_PASSWORD` or `MARIADB_ROOT_PASSWORD`, `MONGO_INITDB_ROOT_USERNAME`, `REDIS_PASSWORD`). Bitnami images are backed up as plain files.

On restore, the pod starts with an empty data folder, the image creates a fresh database from its environment, and Cloudify imports the dump.

### Labels for apps and compose files

An app can say how it is backed up with labels, instead of Cloudify guessing from the image name. Catalog apps use them, and so can your own compose files:

| Label | Value |
|---|---|
| `cloudify.backup.kind` | `postgres`, `mysql`, `mariadb`, `mongo`, `redis`, `minecraft` or `files` |
| `cloudify.backup.skip` | Volumes to leave out, comma-separated (caches, thumbnails) |
| `cloudify.backup.pre` | Command run in the pod before the file backup |
| `cloudify.backup.post` | Command run in the pod after the file backup |

## Restore

Restore from the pod's **Backups** tab (**Stored backups**), from a destination's **Restore from here…** menu in **Settings → Backups**, or with the CLI:

```sh
cloudify backups restore db                          # the latest backup, in place
cloudify backups restore db --snapshot 4f2a9c1e      # a specific backup
cloudify backups restore db --snapshot 4f2a9c1e --as db-copy   # into a new pod
cloudify backups restore mc --node <server>          # onto another server
cloudify backups restore web --from b2               # a pod that no longer exists
```

- In place, the pod is stopped while its data is replaced. The CLI asks you to confirm.
- `--as` restores into a new pod and leaves the original alone.
- `--node` restores onto another server, which also moves the pod there.
- `--from` restores from a destination directly. Use it for pods that were deleted, or on a new cluster after you add the destination again with its recovery key.
- A local folder holds only the backups of the server that wrote them, so restore those on that same server.

List everything stored at a destination, including pods that no longer exist:

```sh
cloudify backups snapshots --from b2
```

### Reconnect to existing backups

After rebuilding a cluster, add the destination again with the same location and its recovery key:

```sh
cloudify backups destinations add b2 --type s3 --endpoint https://s3.eu-central-003.backblazeb2.com \
  --bucket my-backups --access-key KEY --secret-key - --recovery-key -
```

In the console, the **Add backup destination** dialog has a **Recovery key** field for this.

## Test restores

A backup you have never restored is a hope, not a backup. With **Test the restore every week** on (the default for new plans), Cloudify restores the latest backup once a week into a scratch folder and checks that every file came back and that the dump can be read. Results show up in the history and in alerts.

Run one now:

```sh
cloudify backups verify db
```

## Point-in-time database restore

For PostgreSQL, MySQL and MariaDB, Cloudify can keep the database's change log between backups. You can then restore the database to any moment, not only to the time of a backup.

Turn it on in the pod's **Backups** tab with **Restore to any moment**, or:

```sh
cloudify backups enable db --to b2 --point-in-time
```

The pod may restart once to turn on the change log. From then on:

- **PostgreSQL** archives its WAL into a volume of its own (`/var/lib/cloudify-wal` in the pod). Each backup also takes a base backup. A restore lays down the base backup and replays the WAL up to the chosen moment.
- **MySQL and MariaDB** keep binary logs. Each dump records its position in the log. A restore imports the dump and replays the logs up to the chosen moment.
- The change log is uploaded every two minutes and kept for 7 days. Change this with `--window-days`.

Restore to a moment:

```sh
cloudify backups restore db --to-time "10m ago"
cloudify backups restore db --to-time 15:04                    # today, in your computer's time zone
cloudify backups restore db --to-time 2026-12-07T15:04:00Z
```

In the console, the pod's **Backups** tab has the same choice.

Because the log is uploaded every two minutes, the last minute or two before a server is lost may be missing.

Turn it off with `--no-point-in-time`. That stops shipping the log and frees the space it used on the server.

## Alerts

A failed backup, a destination that fails its weekly check, and a failed upload of the cluster recovery file raise a "backup failed" alert. When it works again you get a "back to normal" message. See [Health and monitoring](/features/health-and-monitoring).
