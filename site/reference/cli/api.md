# cloudify api

Call the Cloudify API directly (prints the JSON response)

```sh
cloudify api <method> <path> [flags]
```

Examples:

```sh
cloudify api GET /metrics/nodes/self?range=1h
cloudify api POST /pods/web/restart
cloudify api PATCH /backups/destinations/ID --data '{"clusterState":false}'
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-d`, `--data` |  | JSON request body ('-' reads stdin) |

