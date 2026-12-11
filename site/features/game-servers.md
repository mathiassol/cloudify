# Game servers

This page covers running game servers on Cloudify: deploying one from the catalog or from a Pterodactyl or Pelican egg, the console, player counts, scheduled restarts with warnings, clean stops, reinstalling, giving friends access, and publishing the game port.

A game server is an ordinary [pod](/features/pods) with a few extra settings, so everything else (files, backups, snapshots, moving between servers) works the same way.

## Deploy a game server

### From the catalog

The built-in catalog has a Minecraft Java template (Vanilla, Paper, Fabric, Forge, NeoForge, Quilt and Purpur, with Modrinth mods). Deploy it from **Apps** in the console, or:

```sh
cloudify templates show minecraft-java
cloudify deploy minecraft-java --name mc \
  --set type=PAPER --set version=1.21.1 --set memory=6G \
  --endpoint mc.example.dev:tcp:25565 --wait
```

See the [app catalog](/features/catalog) for templates in general.

### From an egg

Eggs are Pterodactyl and Pelican server templates, available for hundreds of games. Import one and it becomes a template:

```sh
cloudify migrate egg https://raw.githubusercontent.com/pelican-eggs/minecraft/main/java/paper/egg-paper.json
cloudify deploy egg-paper --name survival --set port=25565 --set eula=true
```

In the console: **Migrate → Egg**, paste the address or JSON, then **Deploy a server from it**.

A server deployed from an egg has:

- the egg's variables as settings, plus **Runtime image**, **Game port** and **Memory (MB)**;
- the egg's install script, which runs once before the first start (follow it in the **Logs** tab);
- the console turned on, and the egg's stop command;
- player counts, for Minecraft and Steam games;
- the egg's config files, kept in step with the settings at every start (see below).

Minecraft eggs add a setting to accept the Minecraft EULA. The server does not start until you accept it.

To move existing servers from a panel with their files, see [migrate](/features/migrate#game-servers-from-pterodactyl-or-pelican).

## The console

With the console on, you type commands straight into the game server, as on a panel. It is not a shell: people with console access cannot run programs on the server.

Turn it on in the pod's **Settings** tab, section **Game server → Console**, or:

```sh
cloudify pods edit mc --console
```

This restarts the pod. Servers from eggs have it on already. The console works for programs that read commands from their input; it is available for container pods.

Use it:

- **Console**: the **Logs** tab shows a command line under the output when the pod has a console and you have the `pods.console` permission. Press the up arrow for earlier commands.
- **CLI**:
  ```sh
  cloudify console mc say Hello everyone    # send one command
  cloudify console mc                       # live output; every line you type is sent (Ctrl-D to leave)
  ```
- **Schedules**: a task can type a command on a schedule (see below).

## Player counts

Cloudify can ask a game server how many players are on and show it on the pod page, such as "3/20 players". It asks every 30 seconds.

Two protocols are supported:

| Protocol | Games |
|----------|-------|
| `minecraft` | Minecraft Java edition (server list ping) |
| `source` | Steam games that answer the Steam query (A2S): CS2, Rust, Valheim, ARK, Garry's Mod and others |

Set it in **Settings → Game server → Ask for players with**, with the **Query port** (for Minecraft usually 25565; for Steam games the query port, often the game port + 1), or:

```sh
cloudify pods edit mc --query minecraft:25565
cloudify pods edit rust --query source:27015
cloudify pods edit mc --query off
```

The port is the port inside the pod. Servers from eggs set this for Minecraft and Steam eggs.

## Scheduled restarts with a warning

Use the pod's **Schedule** tab, or `cloudify schedules add`. A restart or stop can warn players first: Cloudify types a message into the console, waits, then restarts.

```sh
cloudify schedules add mc --name restart --cron "0 5 * * *" --restart \
  --warn "say Restarting in 1 minute" --warn-seconds 60
cloudify schedules add mc --name announce --cron @hourly --console "say Vote for us!"
cloudify schedules add mc --name nightly --cron "CRON_TZ=Europe/Oslo 0 5 * * *" --restart
```

In the console, choose **Restart** or **Stop** under **What it does**, and fill in **Warn players first** and **Seconds ahead**. **Type a console command** sends a command on a schedule.

`--warn` works with `--restart` and `--stop`; `--warn-seconds` defaults to 60. See [schedules](/features/schedules) for cron syntax, history and the other task types.

## Clean stops

Many game servers need a command to save the world before they exit. A pod with a **stop command** (such as `stop` for Minecraft) gets that command typed into its console when it stops or restarts. Cloudify waits up to a minute for the server to exit by itself before the usual stop.

Servers from eggs use the egg's stop command. Egg stop commands that are a signal other than `^C` (for example `^D`) are treated as a plain stop.

## Config files kept in step

Eggs describe config files (such as `server.properties`) and which values to write into them from the settings. Cloudify edits these files in the server's volume **before every start**, so changing a setting in Cloudify changes the game's config. Supported formats: properties, ini, yaml, json and plain file. The `xml` format is not supported yet.

## Run the install again

To run the egg's install script again (for example after it failed, or to reset the server files), use **Run the install again** in the pod's menu (the three dots). It may overwrite server files, and the pod restarts. Follow it in the **Logs** tab. You need `pods.manage` on the pod.

## Give friends access

To let someone start and stop the server, use the console and manage files, without changing settings, opening a shell or deleting the pod: open the pod, click **Share**, and choose **Game server**. Send them an invite link, or pick an existing user.

The "Game server" level is these permissions on the pod:

| Permission | Allows |
|------------|--------|
| `pods.view` | See the pod |
| `pods.logs` | Read the output |
| `pods.power` | Start, stop and restart |
| `pods.console` | Type console commands |
| `pods.files.read` | Browse and download files |
| `pods.files.write` | Upload, edit and delete files |

The same from the CLI, as an invite link:

```sh
cloudify invites create --note "Alex" \
  --grant pods.view@pod:mc --grant pods.logs@pod:mc --grant pods.power@pod:mc \
  --grant pods.console@pod:mc --grant pods.files.read@pod:mc --grant pods.files.write@pod:mc
```

See [users and permissions](/features/users-and-permissions) for more.

## Publish the game port

Players connect through a TCP or UDP [endpoint](/features/domains-and-endpoints):

```sh
cloudify endpoints add mc.example.dev --pod mc --port 25565 --kind tcp --srv minecraft
cloudify endpoints add rust.example.dev --pod rust --port 28015 --kind udp
cloudify endpoints add mc2.example.dev --pod lobby --port 25565 --kind tcp --public-port 25566
```

- `--kind` is `tcp` or `udp`. Check which one your game uses; some need both, as two endpoints.
- `--public-port` is the port players use, if it differs from the pod's port.
- `--srv minecraft` adds an SRV record, so Minecraft players can leave out the port.

Raw TCP and UDP ports are reachable directly on servers with a public IP, through UPnP on home routers, or through another server of the cluster that has a public IP. See [networking](/features/networking).

Test it like a player would:

```sh
cloudify endpoints check mc.example.dev
```

Or play privately without publishing anything:

```sh
cloudify forward mc 25565      # then connect to localhost:25565
```

## Limits

- The console is for container pods only; VM and sandbox pods do not have one yet.
- Player counts work for Minecraft Java and the Steam query only. Other protocols (such as GameSpy or Bedrock's ping) are not supported yet.
- Egg config files in `xml` format, and egg variable rules (such as `required|integer|between:..`), are not handled yet.
- UDP endpoints of a pod with copies go to the original only.

## Related

- [Migrate](/features/migrate)
- [Schedules](/features/schedules)
- [Backups](/features/backups)
