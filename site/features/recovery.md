# Disaster recovery

This page explains how to rebuild your cluster when every server is gone, and what you must keep outside Cloudify for that to work.

If only one server is lost and others still run, you do not need this page. The cluster keeps running on the others; see [High availability](/features/high-availability) for bringing its pods back.

## What you need to rebuild

A cluster has two parts:

1. **The cluster itself:** its keys, users, settings, secrets, pods, endpoints and backup plans. This is in the **recovery file**.
2. **The pods' data:** volumes and databases. This is in your [off-site backups](/features/backups).

With both, a single fresh server can bring everything back. You can get the recovery file in two ways:

- **From a backup destination.** Cloudify stores an encrypted copy of the recovery file at every backup destination once a day. You only need the destination's location and its **recovery key**.
- **From a file you downloaded.** You can download the recovery file yourself, encrypted with a passphrase you choose.

## Keep these safe

Store these outside Cloudify, for example in a password manager, and not on the servers themselves:

| What | Why | Where you get it |
|---|---|---|
| The recovery key of each backup destination | Without it, nobody can read the backups or the daily recovery file stored there. | `cloudify backups destinations key <name>`, or **Recovery key…** in the destination's menu in **Settings → Backups** |
| The destination's access details | To reach the storage: bucket, endpoint and access key for S3; host, user and SSH key for SFTP. | Your storage provider |
| A downloaded recovery file and its passphrase (optional) | A second way in, that does not depend on the backup destination. Store the file and the passphrase in different places. | See below |

::: warning
The recovery file holds the cluster's keys and every secret. Anyone with the file and its passphrase, or with a destination's access details and recovery key, can rebuild your cluster and read its data. Treat them like the keys to your servers.
:::

### Download a recovery file

Only owners can download the recovery file, and every download is recorded in the audit log.

In the console, use **Download recovery file** in the **Cluster recovery** panel (in **Settings → Backups**). Or with the CLI:

```sh
cloudify system recovery-file                       # asks for a passphrase (12+ characters)
cloudify system recovery-file -o cloudify-recovery.cfy --passphrase-file pass.txt
```

The default file name is `cloudify-recovery-<date>.cfy`. A downloaded file reflects the cluster at that moment, so download a new one after big changes. The daily copy at your backup destinations stays current on its own.

## Rebuild from a backup destination

1. Get a fresh Linux server (Ubuntu 22.04+ or Debian 12+). See [Install](/guide/install) for the requirements.
2. Install Cloudify without running the setup wizard:

   ```sh
   curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo CLOUDIFY_NO_SETUP=1 bash
   ```

3. Run `cloudifyd recover` with the destination's details. Give `-` to type secrets instead of putting them on the command line:

   ```sh
   # S3-compatible storage
   sudo cloudifyd recover --type s3 --endpoint https://s3.eu-central-003.backblazeb2.com \
     --bucket my-backups --access-key KEY --secret-key - --recovery-key -

   # A local folder (for example a mounted network share)
   sudo cloudifyd recover --type local --path /mnt/backups/cloudify --recovery-key -

   # SFTP: give a private key file the account accepts
   sudo cloudifyd recover --type sftp --host u123.your-storagebox.de --port 23 --user u123 \
     --ssh-key ~/.ssh/id_ed25519 --recovery-key -
   ```

   Use the same `--path` (and `--region`, if any) that the destination had.

4. The command fetches the newest recovery file, restores the cluster's keys and state, and starts Cloudify. It prints the pods to bring back.

## Rebuild from a recovery file

1. Install Cloudify without the setup wizard, as in step 2 above.
2. Copy the recovery file to the server and run:

   ```sh
   sudo cloudifyd setup --restore cloudify-recovery.cfy
   ```

   It asks for the passphrase. When the command does not run in a terminal, pass it with `--passphrase-file`.

## After the rebuild

The new server is the first server of the rebuilt cluster. Your accounts, passwords, access tokens and settings work as before. Then:

1. **Restore the pods' data.** Each pod comes back from its latest backup and lands on this server:

   ```sh
   cloudify backups ls
   cloudify backups restore db
   cloudify backups restore web
   ```

   To restore a pod that is in the backups but not in the cluster any more, use `--from <destination>`. See [Backups](/features/backups#restore).

2. **Add more servers** as usual with `cloudify nodes add` or **Nodes → Add server**. See [Add servers](/guide/add-servers).

What does not come back:

- **The old servers.** They are not part of the rebuilt cluster. The command lists them by name. To use one of those machines again, reinstall it and add it as a new server.
- **Snapshots.** They lived on the old servers' disks. Off-site backups are what bring data back.
- **Pods without a backup plan.** Their settings come back, but their data does not.

::: tip Practice it
Recovery is easier the second time. Try it once on a spare VM with a test destination, so you know your recovery key and access details work. [Test restores](/features/backups#test-restores) check the backups themselves every week.
:::

## Options

Both `cloudifyd recover` and `cloudifyd setup --restore` refuse to run on a server that is already set up (one that has `/etc/cloudify/cloudifyd.json`). Restore onto a fresh server.

`cloudifyd recover` also takes:

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `/etc/cloudify/cloudifyd.json` | Config file to write. |
| `--data` | `/var/lib/cloudify` | Data directory. |
| `--listen` | `127.0.0.1:7080` | HTTP listen address. |
| `--no-start` | | Do not enable and start the systemd service. |
