# The CLI

The `cloudify` command-line tool can do everything the console can. This page covers installing it on Windows, macOS and Linux, signing in, switching between clusters, output for scripts, updating it, and the guide for AI agents.

The CLI is separate from the server daemon (`cloudifyd`). It talks to your cluster's API over HTTPS with your own account and permissions. Every command and flag is listed in the [CLI reference](/reference/cli).

## Install

Your console serves the CLI that matches your cluster's version. The console's **CLI** page shows the commands below with your address filled in.

### macOS and Linux

```sh
curl -fsSL https://console.example.dev/cli.sh | sh
```

The script picks the right build for your system (amd64 or arm64) and installs it to `/usr/local/bin`, or to `~/.local/bin` if `/usr/local/bin` is not writable. No `sudo` needed. If it uses `~/.local/bin` and that folder is not on your `PATH`, it tells you what to add.

### Windows

In PowerShell:

```sh
irm https://console.example.dev/cli.ps1 | iex
```

This installs `cloudify.exe` to `%LOCALAPPDATA%\Programs\cloudify` for your user and adds that folder to your `PATH`. Open a new terminal afterwards.

### Manual download

Each release on GitHub (`github.com/mathiassol/cloudify/releases`) has these CLI builds:

| System | File |
|---|---|
| Linux, x86_64 | `cloudify-linux-amd64` |
| Linux, ARM 64-bit | `cloudify-linux-arm64` |
| macOS, Intel | `cloudify-darwin-amd64` |
| macOS, Apple silicon | `cloudify-darwin-arm64` |
| Windows, x86_64 | `cloudify-windows-amd64.exe` |
| Windows, ARM 64-bit | `cloudify-windows-arm64.exe` |

Your console serves the same files at `https://console.example.dev/dl/<file>`. Rename the file to `cloudify` (or `cloudify.exe`), make it executable on Linux and macOS (`chmod +x cloudify`), and put it on your `PATH`.

Every server also has the CLI installed at `/usr/local/bin/cloudify`.

Check the version with:

```sh
cloudify --version
```

## Sign in

```sh
cloudify login https://console.example.dev
```

The CLI prints a link and a code and opens your browser. Approve the sign-in in the console, and the CLI saves an access token. If no browser can open (for example over SSH), add `--no-browser` and open the link yourself.

| Flag | Meaning |
|---|---|
| `--name` | Name to save this cluster under. Default: the host name, for example `console.example.dev`. |
| `--token` | Use an existing access token instead of approving in the browser. |
| `--no-browser` | Do not try to open a browser. |

Other commands:

```sh
cloudify whoami     # who you are and which permissions you have
cloudify logout     # forget the token for the current cluster
```

You create access tokens for scripts and CI in the console under **Account → Access tokens**.

## Several clusters

You can sign in to more than one cluster. Each login is saved under a name, and one of them is the current one.

```sh
cloudify context ls              # saved clusters; * marks the current one
cloudify context use home        # switch the current cluster
cloudify pods ls --server work   # use another saved cluster for one command
```

The logins are stored in `config.json` in a `cloudify` folder of your user's config directory:

| System | Location |
|---|---|
| Linux | `~/.config/cloudify/config.json` |
| macOS | `~/Library/Application Support/cloudify/config.json` |
| Windows | `%AppData%\cloudify\config.json` |

The file holds access tokens, so it is readable only by you. Set `CLOUDIFY_CONFIG` to use another file.

For scripts and CI you can skip the config file: when both `CLOUDIFY_URL` and `CLOUDIFY_TOKEN` are set, the CLI uses them.

```sh
export CLOUDIFY_URL=https://console.example.dev
export CLOUDIFY_TOKEN=…
cloudify pods ls
```

## Output for scripts: `--json`

Every command accepts `--json`. The output is the full JSON answer from the API, so scripts and tools such as `jq` can read it:

```sh
cloudify pods ls --json | jq -r '.pods[].name'
```

With `--json`, errors are printed to stderr as JSON too: `{"error":{"code":"…","message":"…"}}`.

Exit codes:

| Code | Meaning |
|---|---|
| 0 | Success |
| 1 | Any other error |
| 3 | Not signed in, or the token is no longer valid |
| 4 | Permission denied |
| 5 | Not found |

## Confirmations: `-y`

Commands that delete data or change a lot ask before they act, for example `cloudify pods rm` or `cloudify system update`. In a script nobody can answer, so the command stops. Add `-y` (or `--yes`) to confirm in advance:

```sh
cloudify pods rm web -y
```

## Update the CLI

```sh
cloudify self-update
```

By default the CLI updates itself to the version your cluster runs, so the two always match. It downloads the signed release from GitHub and checks its signature and checksum before replacing itself.

| Flag | Meaning |
|---|---|
| `--latest` | The latest release instead of your cluster's version. |
| `--version` | A specific version, for example `--version 0.1.27`. |

When you are not signed in, `self-update` installs the latest release.

## For AI agents

```sh
cloudify agent-guide
```

prints a short operating guide for AI agents such as Claude Code: how to look around, deploy, publish and troubleshoot with the CLI, and how to read its output. Point your agent at it before it starts.

Agents that speak MCP can run `cloudify mcp` instead, which offers every CLI command as a tool with the signed-in person's permissions. `cloudify mcp --read-only` offers only the commands that change nothing. See [AI agents](/features/ai-agents).
