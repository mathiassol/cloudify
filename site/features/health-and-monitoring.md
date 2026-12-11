# Health and monitoring

Cloudify watches your pods, servers, disks and endpoints and tells you when something breaks. This page covers health checks, alerts and notification channels, quiet hours, personal notifications, the metrics history and searching logs.

## Health checks

A pod can be running and still not work, for example a web app that hangs. A health check finds that out and restarts the pod.

There are three kinds of checks:

| Check | Passes when |
|---|---|
| HTTP | A `GET` on the pod's port and path answers with a status from 200 to 399. |
| TCP | A connection to the pod's port opens. |
| Command | A command run inside the pod exits with code 0. |

Set it in the **Health check** panel in the pod's **Settings** tab, or with the CLI:

```sh
cloudify pods health web                          # show the check and its state
cloudify pods health web http:8080/healthz
cloudify pods health mc tcp:25565 --grace 300     # slow to start
cloudify pods health db 'cmd:pg_isready -U postgres'
cloudify pods health web off
```

| Flag | Default | Meaning |
|---|---|---|
| `--interval` | 15 | Seconds between checks. |
| `--timeout` | 5 | Seconds to wait for an answer. |
| `--failures` | 3 | Failed checks in a row before the pod counts as unhealthy. |
| `--grace` | 60 | Seconds after a start before failures count. Use more for game servers and other slow starters. |
| `--no-restart` | | Only report, do not restart the pod. |

You can also set a check when you create a pod with `--health http:8080/healthz` (also `tcp:PORT`, `cmd:COMMAND` or `off`). Catalog apps and compose files can declare their check with the `cloudify.health` label.

A pod shows as **Running (checking)** until its first check passes, then **Running** while checks pass, and **Unhealthy** after the set number of failures in a row. An unhealthy pod is restarted, unless restarts are off or it already failed again after several restarts in a short time.

Health checks also decide which [copies of a pod](/features/high-availability#several-copies-with-load-balancing) get traffic, and whether an [image update](/features/image-updates) is kept or rolled back.

## Alerts

Cloudify raises an alert when something needs your attention, and a "back to normal" message when it is fixed. Each alert is sent once, by the server that saw it. These are the alerts, grouped by category:

| Category | Alerts |
|---|---|
| `pods` | A pod crashed and was restarted; keeps crashing (3 times in 10 minutes); cannot start; fails its health check; a deploy from Git failed; a scheduled task failed; a newer image is available; a pod was updated to a newer image, or the update failed and was rolled back; a pod was started on another server by failover; a cut-off server stopped its failover pods |
| `endpoints` | A website or game endpoint stops answering |
| `servers` | A server went offline (after 1 minute) |
| `disk` | A server is running out of disk space; a pod's volumes are nearly at its disk budget (90%) |
| `backups` | A backup or test restore failed; a pod's volumes could not be copied to another server (replication) |
| `updates` | A Cloudify update is available, finished, or was rolled back |
| `security` | An unknown SSH key appeared on a server; someone logged in to a server over SSH |

A server counts as low on disk when the disk that holds Cloudify's data has less than 5 GB free, or less than 10% free and less than 50 GB. Below 2 GB (or 3% and less than 20 GB) the alert is critical.

### Endpoint monitoring

Every 2 minutes Cloudify checks each active endpoint whose pod is running:

- **HTTP endpoints:** an HTTPS request to the address. Any answer from the app counts, also 404 or 401. Gateway errors from Cloudflare (502, 503, 504, 520 to 530) count as a failure.
- **TCP endpoints:** a connection to the public address and port. A server behind the same router as the address cannot test it from inside (hairpin NAT), so another server of the cluster with a different public address does the check.
- **UDP endpoints** are not checked, because that needs the game's own protocol.

After 3 failures in a row you get an "unreachable" alert.

::: details Not checked yet
A TCP endpoint forwarded on a home router cannot be checked when you have only one server, or when every server shares the same public address. That needs a checker outside the cluster, which is not built yet.
:::

## Notification channels

Send alerts to Discord, Slack, Telegram, ntfy, webhooks or email. Add channels in **Settings → Notifications → Notification channels**, or with the CLI. Cloudify sends a test message before it saves a channel.

```sh
cloudify notify add discord --url https://discord.com/api/webhooks/...
cloudify notify add slack --url https://hooks.slack.com/services/...
cloudify notify add ntfy --url https://ntfy.sh/my-secret-topic --min critical
cloudify notify add telegram --token 123:ABC --chat-id 42 --categories pods,servers
cloudify notify add webhook --url https://example.dev/hooks/cloudify --signing-secret ...
cloudify notify add email --smtp-host smtp.example.com --smtp-user me --smtp-password ... \
  --from cloudify@example.com --to me@example.com
```

Choose what each channel gets:

| Flag | Default | Meaning |
|---|---|---|
| `--min` | `warning` | Minimum importance: `info`, `warning` or `critical`. |
| `--categories` | everything | Only these: `pods`, `endpoints`, `servers`, `disk`, `backups`, `updates`, `security`. |
| `--no-recoveries` | | Do not send "back to normal" messages. |
| `--quiet`, `--tz` | | Quiet hours, see below. |
| `--name` | | A name for the channel. |

Settings per type:

- **Discord, Slack, ntfy, webhook:** `--url`. ntfy takes an access token with `--token` for protected topics.
- **Webhook:** `--signing-secret` adds an `X-Cloudify-Signature` header so your endpoint can verify the request.
- **Telegram:** `--token` (the bot token) and `--chat-id`.
- **Email:** `--smtp-host`, `--smtp-port` (default 587, or 465 with `--smtp-tls tls`), `--smtp-user`, `--smtp-password`, `--smtp-tls` (`starttls`, `tls` or `none`), `--from` and `--to` (comma-separated).

Other commands:

```sh
cloudify notify ls
cloudify notify test <channel>
cloudify notify rm <channel>
cloudify notify history        # recent notifications from every server
```

The console's **Recent notifications** list shows everything from the last 30 days with the delivery result per channel. Setting up shared channels needs the `settings.manage` permission.

### Quiet hours

During quiet hours a channel only gets critical alerts. Everything else is held back.

```sh
cloudify notify add telegram --token 123:ABC --chat-id 42 --quiet 22:00-07:00 --tz Europe/Oslo
```

The window can cross midnight. In the console, use **Quiet hours** with **From**, **Until** and **Time zone**.

## Personal notifications

Everyone can also set up their own channels in **Account → My notifications**, without admin rights. They get only alerts about what they are allowed to see, and they can narrow it down to some projects or pods.

```sh
cloudify notify mine add email --to me@example.com --projects shop
cloudify notify mine add ntfy --url https://ntfy.sh/my-secret-topic --min critical
cloudify notify mine add telegram --token 123:ABC --chat-id 42 --pods web,api
cloudify notify mine ls
cloudify notify mine test <channel>
cloudify notify mine rm <channel>
```

Personal channels can be email, Telegram, ntfy, Discord, Slack or webhooks, and take `--min`, `--categories`, `--projects` and `--pods`.

- **Email** goes through an SMTP server an admin picked. The admin turns this on for an email channel with `--personal-relay`, or **Also send people's personal emails** in the console.
- **Webhooks** only reach public internet addresses, never your servers or private networks.

## Metrics history

Each server records CPU, memory, disk and network use for itself and for each of its pods. Charts are on the **Nodes** page for servers and on a pod's **Overview** tab, for the last hour, 24 hours, 7 days or 30 days.

- 1-minute points are kept for a day, 5-minute points for a week and hourly points for a month.
- History is stored on the server that measured it. When a pod moves, its history moves with it.
- The pod history includes network traffic and the size of its volumes.

For the current CPU and memory use of a pod:

```sh
cloudify pods stats web
```

## Logs

Each server copies its pods' console output into daily files, so you can search and download it after the pod restarted or moved.

In the console, open a pod's **Logs** tab for the live output and **Search history** for stored logs. From the CLI:

```sh
cloudify logs web                                  # the last 200 lines
cloudify logs web -f                               # follow live output
cloudify logs web --grep error --since 7d          # search the stored history
cloudify logs web --grep 'timeout|refused' --regex --since 24h
cloudify logs web --all --since 30d > web.log      # everything kept, with times
```

| Flag | Default | Meaning |
|---|---|---|
| `-f`, `--follow` | | Stream new output. |
| `-n`, `--tail` | 200 | Lines of recent output. |
| `-g`, `--grep` | | Search the stored history for this text. |
| `--regex` | | `--grep` is a regular expression. |
| `--since` | `24h` | How far back to search: `2h`, `7d`, or an RFC 3339 time. |
| `--all` | | Print everything stored since `--since`, with times. |

Reading logs needs the `pods.logs` permission on the pod.

### Log retention

By default logs are kept for 7 days and at most 500 MB per pod (compressed). When a pod writes more, the oldest days go first. Change both in **Settings → General → Pod logs** (**Keep for (days)**, 1 to 365, and **At most per pod (MB)**).

When a pod moves to another server, its stored logs move with it.
