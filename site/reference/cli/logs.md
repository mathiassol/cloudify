# cloudify logs

Print a pod's console output, or search its stored history

```sh
cloudify logs <pod> [flags]
```

Examples:

```sh
cloudify logs web -f                          # follow live output
cloudify logs web --grep error --since 7d      # search the stored history
cloudify logs web --grep 'timeout|refused' --regex --since 24h
cloudify logs web --all --since 30d > web.log  # everything kept, with times
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--all` |  | print everything stored since --since, with times |
| `-f`, `--follow` |  | stream new output |
| `-g`, `--grep` |  | search the stored history for this text |
| `--regex` |  | --grep is a regular expression |
| `--since` | `24h` | how far back to search: 2h, 7d, or a time (RFC 3339) |
| `-n`, `--tail` | `200` | lines of history |

