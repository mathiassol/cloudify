package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

const agentGuide = `# Cloudify — guide for AI agents

You are operating a Cloudify cluster through the ` + "`cloudify`" + ` CLI. Cloudify runs
"pods" (containers, gVisor sandboxes or KVM VMs) on the user's own servers and
publishes them on the user's Cloudflare domains. Every command accepts --json for
structured output and returns a non-zero exit code on failure
(3 = not logged in, 4 = permission denied, 5 = not found).

MCP clients can run ` + "`cloudify mcp`" + ` instead: every command below is then a tool
(pods ls → pods_ls, positional arguments in "args", flags as named options).

## Orient yourself
  cloudify whoami --json            # who you are and what you may do
  cloudify nodes ls --json          # servers (CPU/RAM/KVM)
  cloudify pods ls --json           # existing pods and their status
  cloudify templates ls             # app catalog (minecraft-java, static-site, node-app, …)
  cloudify templates show <id>      # parameters for a template
  cloudify endpoints zones          # domains you can publish on

## Deploy from a template (preferred for known apps)
  cloudify deploy minecraft-java --name mc \
    --set type=NEOFORGE --set version=1.21.1 --set memory=6G \
    --set modrinth=create,jei,sodium \
    --endpoint mc.example.dev:tcp:25565 --wait
Lists are comma-separated. Use --dry-run to see the rendered pod spec first.

## Generic pods (anything else)
  cloudify pods create box --image ubuntu:24.04 --command "sleep infinity" -v /root -v /srv
  cloudify pods create api --image node:22 -p 3000 -e NODE_ENV=production -v /app
  cloudify pods create vm1 --isolation vm --image ubuntu-24.04 --cpu 2 --memory 4096
  cloudify pods wait <pod>          # blocks until running, prints progress
Volumes (-v) persist across restarts and image changes; everything else in a
container is ephemeral. Change a pod with ` + "`cloudify pods edit`" + ` (restarts it).

## Work inside a pod
  cloudify exec <pod> -- <cmd> [args]          # run a command, prints stdout/stderr, returns exit code
  cloudify exec <pod> --sh 'apt-get update && apt-get install -y git'
  echo "content" | cloudify files write <pod>:/path/file
  cloudify files cat <pod>:/path/file
  cloudify files ls <pod>:/path
  cloudify cp ./local <pod>:/remote/   and   cloudify cp <pod>:/remote ./local
  cloudify logs <pod> -n 200                    # console output (-f to follow)
  cloudify ssh <pod>                            # real SSH (scp/sftp via: cloudify ssh-config)
  cloudify keys add ~/.ssh/id_ed25519.pub       # your key; installed on servers if you have Server login
  cloudify keys servers                         # every key on every server, password login, failed logins
For long tasks use exec with --timeout (max 1800s) or run them in the background
inside the pod (e.g. nohup … &) and poll with exec.

## Publish
  cloudify endpoints add app.example.dev --pod api --port 3000            # HTTPS via Cloudflare
  cloudify endpoints add mc.example.dev --pod mc --port 25565 --kind tcp --srv minecraft
TCP/UDP endpoints are reached directly when the server has its own public IP
(VPS), via UPnP on home routers, or through another cluster server with a public
IP (automatic). Otherwise ` + "`cloudify endpoints ls`" + ` shows a forwardHint for the router.
  cloudify endpoints check mc.example.dev       # test from this machine (DNS, TCP, Minecraft ping)
  cloudify forward <pod> 25565                  # private access on localhost, nothing public
  cloudify endpoints add … --replace-dns        # replace stale records on the name
  cloudify dns ls example.dev                   # records and which ones Cloudify owns
  cloudify dns cleanup example.dev              # remove leftovers of deleted endpoints

## Secrets
  cloudify secrets set DB_PASSWORD --scope pod --target api --value '…'
  cloudify pods edit api --secret DB_PASSWORD           # injects as env var
Scopes: global (all servers), machine (one server), project (shop or shop/production:
only the project's people see it) and pod (one pod).

## Sharing access
  cloudify invites create --note "friend" --grant 'pods.*@pod:mc'      # one-time link
  cloudify users grant alex 'pods.files.write@pod:mc' 'pods.terminal@pod:mc'
  cloudify grants                                         # all grantable actions
  cloudify projects share shop ann --level developer      # a whole project (or --env staging)

## Rules of thumb
- Prefer templates; check ` + "`templates show`" + ` before guessing parameters.
- Always ` + "`pods wait`" + ` after create/deploy and read ` + "`logs`" + ` if it fails.
- Pod names are DNS labels (lowercase, digits, '-').
- Deleting a pod deletes its volumes: never run ` + "`pods rm`" + ` without the user's consent.
`

func agentGuideCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agent-guide",
		Short: "Print an operating guide for AI agents driving this CLI",
		Run:   func(cmd *cobra.Command, args []string) { fmt.Print(agentGuide) },
	}
}
