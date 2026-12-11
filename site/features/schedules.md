# Scheduled tasks

A scheduled task does something to one pod on a schedule: run a command inside it, restart, start or stop it, take a snapshot, back it up, or type a line into a game server's console. Typical uses are saving a game world every 30 minutes, a nightly restart with a warning to players, or an hourly snapshot of a database.

## Add a task

### In the console

Open the pod, go to the **Schedule** tab and add a task:

- **Name**, for example `nightly-restart`.
- **What it does**: **Run a command**, **Type a console command**, **Restart**, **Stop**, **Start**, **Take a snapshot** or **Back up off-site**.
- **When**: **Every hour**, **Every day at**, **Every Monday at**, or **Custom (cron)**.
- **On**: a switched-off task keeps its settings but does not run.

### With the CLI

Choose exactly one action per task:

```sh
cloudify schedules add mc --name save --cron "*/30 * * * *" --command "rcon-cli save-all"
cloudify schedules add mc --name nightly-restart --cron "CRON_TZ=Europe/Oslo 0 5 * * *" --restart
cloudify schedules add db --name hourly-snapshot --cron @hourly --snapshot
cloudify schedules add db --name nightly-backup --cron "0 3 * * *" --backup
cloudify schedules add mc --name announce --cron @hourly --console "say Welcome to the server"
```

| Flag | Meaning |
|---|---|
| `--name` | Task name, unique per pod (default: the action) |
| `--cron` | When to run (see below) |
| `--command "..."` | Run a shell command inside the pod |
| `--timeout` | Stop the command after this long, for example `30m` (default 10 minutes, at most 24 hours) |
| `--console "..."` | Type this line into the pod's console |
| `--restart`, `--start`, `--stop` | Change the pod's power state |
| `--snapshot` | Take a snapshot of the pod's volumes |
| `--backup` | Back the pod up off-site (the pod needs a backup plan) |
| `--warn "..."`, `--warn-seconds` | With `--restart` or `--stop`: type a warning into the console first (default 60 seconds ahead) |
| `--disabled` | Add the task switched off |

## Schedules

Schedules use cron syntax with five fields:

```text
minute  hour  day-of-month  month  weekday
  0      4         *          *       *        every day at 04:00
 */30    *         *          *       *        every 30 minutes
  0      5         *          *      1         every Monday at 05:00
```

You can also use `@hourly`, `@daily`, `@weekly`, `@monthly` and `@every <duration>`, such as `@every 6h`.

Without a time zone, a schedule follows the clock of the server that runs the pod. To use your own time zone, start the schedule with `CRON_TZ=`:

```sh
cloudify schedules add mc --name restart --cron "CRON_TZ=Europe/Oslo 0 5 * * *" --restart
```

A task cannot run more often than once a minute.

## Actions

### Run a command

The command runs with `/bin/sh -c` inside the pod, as the pod's user. Its output (the last 8 KB) and exit code are kept in the task's history. A command that exits with anything but 0, or runs past its time limit, counts as failed. The pod must be running.

### Restart, start, stop

These do the same as the buttons on the pod's page. A restart resets files outside volumes, as always.

### Warn players first

For a game server with a console, a restart or stop can first type a warning into the console, a set number of seconds before it happens (0 to 3600):

```sh
cloudify schedules add mc --name restart --cron "0 5 * * *" --restart \
  --warn "say Restarting in 1 minute" --warn-seconds 60
```

In the console, fill in **Warn players first** and **Seconds ahead**. The warning needs the pod to have a console (see [Game servers](/features/game-servers)).

### Type a console command

Types one line (up to 4096 characters) into the pod's console, like you would in the **Logs** tab. The pod needs a console.

### Take a snapshot, back up

A snapshot copies the pod's volumes to other servers. A backup sends them off-site and needs a backup plan on the pod's **Backups** tab first. See [Backups](/features/backups).

## Run, change and remove

Tasks are named `<pod>/<name>` on the command line.

```sh
cloudify schedules ls
cloudify schedules ls --pod mc
cloudify schedules run mc/save          # run now and show the result
cloudify schedules history mc/save      # recent runs
cloudify schedules disable mc/save
cloudify schedules enable mc/save
cloudify schedules rm mc/save
```

In the console, each task's menu has **History**, **Edit** and **Remove**. The history keeps the last 50 runs.

## How tasks run

- The server that runs the pod runs its tasks. When the pod moves to another server, its tasks follow.
- A run never overlaps with the previous run of the same task. If the previous one is still going, the new one is skipped and the history says so.
- If the server was down or busy at the scheduled time, a run up to 10 minutes late still happens. Older missed runs are skipped and recorded as missed.
- When a task fails, Cloudify sends a notification, and another when it works again. Choose where those go on [Health and monitoring](/features/health-and-monitoring).
- Deleting a pod deletes its tasks.

## Permissions

| Task | Needs on the pod |
|---|---|
| See tasks | View pods |
| See a task's history | Read logs |
| Add, change or run a restart, start, stop, snapshot or backup task | Manage pods |
| Add, change or run a command task | Manage pods and Terminal & exec |
| Add, change or run a console task, or one with a warning | Manage pods and Console commands |

A command task runs as the pod's user, which is why it needs the same permission as a terminal.
