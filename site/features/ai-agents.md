# AI agents

An AI assistant such as Claude Code can run your cluster through the Cloudify CLI. This page covers the MCP server (`cloudify mcp`), the agent guide, JSON output, and how permissions apply.

The agent always acts **as you**: it uses your CLI login and can do only what you can do.

## Before you start

Install the CLI and sign in once, on the machine where the assistant runs. See [the CLI guide](/guide/cli).

```sh
cloudify login https://console.example.dev
cloudify whoami
```

## Connect an MCP client

`cloudify mcp` runs a [Model Context Protocol](https://modelcontextprotocol.io) server on standard input and output. Every CLI command becomes a tool with the same arguments: `cloudify pods ls` becomes the tool `pods_ls`, positional arguments go in `args`, and flags are named options. Each tool's description includes the command's help and examples.

### Claude Code

```sh
claude mcp add cloudify -- cloudify mcp
```

For an assistant that should only look, not change anything:

```sh
claude mcp add cloudify -- cloudify mcp --read-only
```

### Other MCP clients

Most clients take a JSON configuration like this:

```json
{
  "mcpServers": {
    "cloudify": { "command": "cloudify", "args": ["mcp"] }
  }
}
```

### Options

| Flag | What it does |
|------|--------------|
| `--read-only` | Offer only commands that look at things (`ls`, `show`, `logs`, `status`, `export`, `audit` and similar) |
| `--timeout` | The longest a single tool call may run (default 10 minutes) |
| `--server` | Use this saved server instead of the current one (see `cloudify context ls`) |

If you are not signed in, `cloudify mcp` stops and tells you to run `cloudify login` first.

### What the tools include

- Every command that runs to completion and prints a result.
- Tools are marked as read-only or not, and changes that remove or replace things (`rm`, `delete`, `restore`, `rollback`, `stop`, `update`, `move` and similar) are marked as destructive, so your client can ask you before running them.
- Tools always run with `--json` and `--yes`: the client, not the CLI, is where you confirm.

Left out on purpose, because they need a terminal, change the CLI itself or run until stopped: `login`, `logout`, `self-update`, `exec`, `shell`, `ssh`, `ssh-proxy`, `ssh-config`, `forward` and `mcp`. Flags that follow output forever (`--follow`, `--watch`) are left out too.

## Permissions

Each tool call runs the CLI with your saved login, so the cluster checks every call against your permissions, exactly as if you had typed the command. The audit log records the actions under your name.

To give an assistant less than you have:

- Use `--read-only`.
- Or create a separate, limited access token under **Account → Access tokens** (**Limit what this token can do**), and save it as its own server for the assistant:

```sh
cloudify login https://console.example.dev --name agent --token cfy_pat_...
cloudify context use <your-usual-server>    # switch your own CLI back
claude mcp add cloudify -- cloudify mcp --server agent
```

See [users and permissions](/features/users-and-permissions) for grants and tokens.

::: warning
Deleting a pod deletes its volumes. Keep your MCP client set to ask before destructive tools, or use `--read-only`.
:::

## The agent guide

Assistants that run shell commands instead of MCP tools can read a short operating guide:

```sh
cloudify agent-guide
```

It explains how to look around (`whoami`, `nodes ls`, `pods ls`, `templates ls`), deploy from a template, create pods, work inside them, publish endpoints, set secrets and share access, plus a few rules of thumb (prefer templates, wait for pods, never delete without asking). Point your assistant at it, for example by adding "run `cloudify agent-guide` first" to its instructions.

## JSON output and exit codes

Every command accepts `--json` for structured output, which scripts and agents can parse:

```sh
cloudify pods ls --json
cloudify whoami --json
```

Commands return a non-zero exit code on failure:

| Code | Meaning |
|------|---------|
| 3 | Not logged in |
| 4 | Permission denied |
| 5 | Not found |

`--yes` (or `-y`) answers yes to confirmations, for scripts that cannot answer prompts.

## Related

- [CLI guide](/guide/cli)
- [CLI reference](/reference/cli)
- [Users and permissions](/features/users-and-permissions)
