# cloudify schedules

Scheduled tasks for pods: run a command, restart, snapshot or back up on a cron schedule

Also: `schedule`, `cron`, `tasks`

## cloudify schedules add

Add a scheduled task

```sh
cloudify schedules add <pod> [flags]
```

```text
Schedules use cron syntax (minute hour day month weekday), descriptors such as
@hourly, @daily, @weekly and @every 6h, and an optional time zone:
"CRON_TZ=Europe/Oslo 0 4 * * *". Without a time zone they follow the server's clock.
```

Examples:

```sh
cloudify schedules add mc --name save --cron "*/30 * * * *" --command "rcon-cli save-all"
cloudify schedules add mc --name nightly-restart --cron "CRON_TZ=Europe/Oslo 0 5 * * *" --restart
cloudify schedules add db --name hourly-snapshot --cron @hourly --snapshot
cloudify schedules add mc --name restart --cron "0 5 * * *" --restart --warn "say Restarting in 1 minute" --warn-seconds 60
cloudify schedules add mc --name announce --cron @hourly --console "say Vote for us!"
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--backup` |  | back up the pod off-site (needs a backup plan) |
| `--command` |  | shell command to run inside the pod |
| `--console` |  | type this into the pod's console (game servers) |
| `--cron` |  | when to run, e.g. "0 4 * * *", @daily, "@every 6h" |
| `--disabled` |  | add the task switched off |
| `--name` |  | task name (unique per pod) |
| `--restart` |  | restart the pod |
| `--snapshot` |  | take a snapshot of the pod's volumes |
| `--start` |  | start the pod |
| `--stop` |  | stop the pod |
| `--timeout` | `0s` | stop the command after this long (default 10m, max 24h) |
| `--warn` |  | with --restart or --stop: type this into the console first |
| `--warn-seconds` | `60` | how long before the restart or stop to warn |

## cloudify schedules disable

Switch a task off

```sh
cloudify schedules disable <pod>/<name>
```

## cloudify schedules enable

Switch a task on

```sh
cloudify schedules enable <pod>/<name>
```

## cloudify schedules history

Show a task's recent runs

```sh
cloudify schedules history <pod>/<name>
```

## cloudify schedules ls

List scheduled tasks

```sh
cloudify schedules ls [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--pod` |  | only this pod's tasks |

## cloudify schedules rm

Remove a scheduled task

```sh
cloudify schedules rm <pod>/<name>
```

## cloudify schedules run

Run a task now and show its result

```sh
cloudify schedules run <pod>/<name> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--wait` | `10m0s` | how long to wait for the result |

