# Updates

Cloudify updates itself from signed releases, one server at a time, and rolls a server back on its own when the new version is not healthy. This page explains how updates are found, what the release notes tell you, how an update runs, and how to roll back or downgrade.

## Finding updates

Each server checks GitHub for new releases about every six hours. To check right away, click **Check now** in **Settings → Updates**, or run:

```sh
cloudify system check
```

When a new release is available, the console shows a banner and **Settings → Updates** shows the release. If you have [notifications](/features/health-and-monitoring) set up, you also get an alert.

Cloudify does not install updates on its own. You decide when to start one.

## Release notes and impact

Each release says, in plain words, what changes and what it means for you:

- **Priority**: low, normal, high or critical. Security fixes are marked as such. Critical and security updates show a banner you cannot dismiss; for other releases you can hide the banner until the next version.
- **Summary and notes**: what is new and what is fixed.
- **Expected downtime**, worked out for your cluster:
  - **Console and API**: with two or more servers there is no console downtime, because servers update one at a time and the others keep serving. A single server pauses for about three seconds, plus extra time if the release says so.
  - **Pods**: most releases leave pods running. A release can say that VM pods restart once, or that all pods restart once.
  - **Connections**: game and TCP ports that use kernel forwarding keep their connections.
  - **Stored data**: when a release changes how data is stored, the state is backed up first and restored automatically if the update is rolled back.
- **Minimum version**: some releases need a newer starting version. Cloudify then tells you which version to install first.

See the notes before updating:

```sh
cloudify system status      # versions per server, available updates, expected downtime
cloudify system releases    # every available version, for upgrades and downgrades
```

## Starting an update

In the console, open **Settings → Updates** and click **Update now**. You can follow each server's progress on the same page.

With the CLI:

```sh
cloudify system update                  # latest release, all servers, one at a time
cloudify system update --node server2   # only this server (repeatable)
cloudify system update --no-wait        # start and return right away
```

The CLI shows the expected downtime and asks before it starts (`-y` skips the question). It then prints each server's progress until the update is done. If you stop watching with Ctrl+C, the update continues on the servers.

You need the **Update Cloudify** permission (`system.update`) to update, roll back or switch versions.

## How an update runs

Servers update one at a time. Servers with the fewest pods go first, so the busiest server updates last, after the others have shown the release is healthy.

On each server:

1. **Download and verify.** The server downloads the new daemon and CLI for its architecture and checks the release's Ed25519 signature and each file's SHA-256 checksum. Releases that are not signed with Cloudify's key are refused.
2. **Self-test.** The new version opens a copy of the server's state database to make sure it can read it.
3. **Prepare.** If the release changes stored data, the state is backed up. The server records a baseline: which pods are running, which endpoints answer, whether the Cloudflare connector runs, whether peers are connected. It also arms a guard timer that can switch back with the old version.
4. **Switch.** `/usr/local/bin/cloudifyd` now points to the new version, and the daemon restarts. Pods, the Cloudflare Tunnel connector and kernel port forwards are not part of the daemon and keep running.
5. **Probation.** For up to four minutes, the new version must bring the server back to its baseline: the state store is writable, pods that were running are running, endpoints answer, the connector runs, and at least one peer has reconnected. When the checks pass several times in a row, the update is committed.

Then the next server starts.

## Automatic rollback

If a server does not pass probation, it switches back to the version it ran before (restoring the state backup if one was made) and restarts. If the new version crashes or hangs so badly that it cannot do this itself, the guard timer does it.

A rollback on any server stops the whole update. Servers that already finished stay on the new version; servers that had not started keep their version. Nothing else changes. The **History** section of **Settings → Updates** shows each server's version changes, with the reason for any rollback.

To stop an update yourself before more servers switch, click **Stop update**, or run `cloudify system cancel`. A server that is restarting at that moment finishes and is health-checked as usual.

## Rolling back by hand

Each server keeps its previous version on standby, so switching back needs no download:

```sh
cloudify system rollback
cloudify system rollback --node server2
```

In the console, use **Roll back** in **Settings → Updates**. The rollback runs one server at a time.

## Installing a specific version or downgrading

You can install any signed release, older ones included:

```sh
cloudify system update 0.1.26
```

In the console, open **Settings → Updates**, find **Install a specific version**, choose a version and confirm. An older version is shown as a downgrade.

A downgrade runs like any update: the older version is downloaded, verified and self-tested against a copy of the state first, and rolled back if it is not healthy.

Servers keep the newest few versions in `/var/lib/cloudify/versions` (the four newest, plus the current and previous ones), so switching between recent versions is fast.

## Servers that cannot update themselves

A server shows **Manual install** when its binaries were not installed by the installer (for example a development build). It cannot switch versions from the console. Reinstall it with the installer, or update it by hand.

## Beta releases

Pre-releases (versions such as `0.3.0-beta.1`) are offered only to servers on the beta channel. To join it, set `"updateChannel": "beta"` in `/etc/cloudify/cloudifyd.json` and restart Cloudify with `sudo systemctl restart cloudifyd`.

## Updating the CLI

The CLI on your own computer updates separately:

```sh
cloudify self-update
```

By default it matches your cluster's version. See [The CLI](/guide/cli#update-the-cli).
