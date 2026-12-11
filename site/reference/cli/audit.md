# cloudify audit

Read or export the audit log (who did what, when)

```sh
cloudify audit [flags]
```

Examples:

```sh
cloudify audit --since 24h
cloudify audit --actor ann --action pod.
cloudify audit --target project:shop --since 30d --format csv -o shop-audit.csv
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--action` |  | exact action, or a prefix ending in '.' (pod.) |
| `--actor` |  | only this user name |
| `--format` |  | download as csv or ndjson instead of a table |
| `--limit` |  | most entries (default 200; 100 000 for downloads) |
| `-o`, `--output` |  | file to write the download to (default: stdout) |
| `--search` |  | free text in actions, targets and details |
| `--since` |  | from this time: 24h, 7d, 2026-12-01 or RFC 3339 |
| `--target` |  | exact target; project:&lt;name&gt; includes its environments and pods |
| `--until` |  | before this time (same forms) |

