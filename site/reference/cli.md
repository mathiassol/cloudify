# CLI reference

Every `cloudify` command and flag, generated from the CLI itself. Run `cloudify <command> --help` for the same text in your terminal. To install the CLI, see [The CLI](/guide/cli).

## Global flags

These work with every command.

| Flag | Default | Meaning |
|---|---|---|
| `--json` |  | machine-readable JSON output |
| `--server` |  | saved server name to use (default: current) |
| `-y`, `--yes` |  | assume yes for confirmations |

## Commands

| Command | What it does |
|---|---|
| [agent-guide](/reference/cli/agent-guide) | Print an operating guide for AI agents driving this CLI |
| [api](/reference/cli/api) | Call the Cloudify API directly (prints the JSON response) |
| [apply](/reference/cli/apply) | Make a project match a project file (config as code) |
| [apps](/reference/cli/apps) | The app catalog: deploy ready-made apps (Nextcloud, Immich, Vaultwarden, ...) |
| [audit](/reference/cli/audit) | Read or export the audit log (who did what, when) |
| [backups](/reference/cli/backups) | Off-site backups: destinations, per-pod plans, restores |
| [compose](/reference/cli/compose) | Run a Docker Compose file: each service becomes a pod in a project |
| [console](/reference/cli/console) | Type commands into a game server's console |
| [context](/reference/cli/context) | List or switch saved servers |
| [cp](/reference/cli/cp) | Copy files/folders between this computer and a pod (pod:/path) |
| [deploy](/reference/cli/deploy) | Deploy an app from the catalog |
| [dns](/reference/cli/dns) | See, add and clean up DNS records in your Cloudflare zones |
| [endpoints](/reference/cli/endpoints) | Publish pods on your domains |
| [exec](/reference/cli/exec) | Run a command in a pod and print its output (non-interactive) |
| [files](/reference/cli/files) | Browse and edit pod files |
| [forward](/reference/cli/forward) | Reach a pod port from this computer (private, no public endpoint needed) |
| [grants](/reference/cli/grants) | List all grantable actions |
| [images](/reference/cli/images) | Image updates: see which pods have a newer image, update them, set automatic updates |
| [invites](/reference/cli/invites) | One-time account invite links |
| [keys](/reference/cli/keys) | Your SSH keys and who can log in to your servers |
| [login](/reference/cli/login) | Sign in to a Cloudify cluster (approve in the browser) |
| [logout](/reference/cli/logout) | Forget the current server's token |
| [logs](/reference/cli/logs) | Print a pod's console output, or search its stored history |
| [mcp](/reference/cli/mcp) | Run an MCP server so AI assistants can use Cloudify (every CLI command becomes a tool) |
| [migrate](/reference/cli/migrate) | Bring things over: game server eggs and panels, Docker containers, Coolify, Dokploy, CapRover, Portainer |
| [moves](/reference/cli/moves) | Recent pod moves between servers |
| [nodes](/reference/cli/nodes) | Servers in the cluster |
| [notify](/reference/cli/notify) | Notification channels: Discord, Slack, Telegram, ntfy, webhooks, email |
| [pods](/reference/cli/pods) | Manage pods |
| [projects](/reference/cli/projects) | Group pods into projects with environments (production, staging, ...) |
| [quotas](/reference/cli/quotas) | Caps on what a user creates or a project holds (pods, CPU, memory, disk) |
| [registries](/reference/cli/registries) | Logins for private container registries (GHCR, Docker Hub, GitLab, self-hosted) |
| [replication](/reference/cli/replication) | Continuous copies of pod volumes on another server, and failover |
| [repos](/reference/cli/repos) | Deploy apps from Git repositories (Dockerfile, compose file, or detected) |
| [roles](/reference/cli/roles) | Manage roles |
| [schedules](/reference/cli/schedules) | Scheduled tasks for pods: run a command, restart, snapshot or back up on a cron schedule |
| [secrets](/reference/cli/secrets) | Manage secrets (global, machine, project or pod scope) |
| [self-update](/reference/cli/self-update) | Update this CLI (to your cluster's version by default) |
| [shell](/reference/cli/shell) | Open an interactive terminal in a pod |
| [snapshots](/reference/cli/snapshots) | Pod snapshots (copied to other servers) |
| [ssh](/reference/cli/ssh) | SSH into a pod (uses your ssh client; falls back to the built-in terminal) |
| [ssh-config](/reference/cli/ssh-config) | Print ~/.ssh/config entries (cfy-&lt;pod&gt;) for ssh, scp, sftp, rsync and VS Code |
| [sso](/reference/cli/sso) | Single sign-on: let people sign in with Google, GitHub, Microsoft, Authentik, Keycloak or any OpenID Connect provider |
| [system](/reference/cli/system) | Cloudify version, updates and rollbacks |
| [templates](/reference/cli/templates) | Browse the app catalog |
| [users](/reference/cli/users) | Manage user accounts |
| [whoami](/reference/cli/whoami) | Show the signed-in user and permissions |
