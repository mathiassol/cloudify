# cloudify mcp

Run an MCP server so AI assistants can use Cloudify (every CLI command becomes a tool)

```sh
cloudify mcp [flags]
```

```text
Runs a Model Context Protocol server on stdin/stdout. Each CLI command is a tool
with the same arguments; calls run as you, with your login and permissions.

Claude Code:     claude mcp add cloudify -- cloudify mcp
Other clients:   {"mcpServers": {"cloudify": {"command": "cloudify", "args": ["mcp"]}}}

--read-only offers only commands that look at things (ls, show, logs, ...).
--server pins the saved server the tools use.
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--read-only` |  | offer only commands that do not change anything |
| `--timeout` | `10m0s` | longest a single tool call may run |

