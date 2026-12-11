# cloudify invites

One-time account invite links

## cloudify invites create

Create an invite link (new account starts with only the given grants)

```sh
cloudify invites create [flags]
```

Examples:

```sh
cloudify invites create --note 'Alex (minecraft)' --grant pods.*@pod:mc
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--grant` |  | grant action[@resource] (repeatable) |
| `--hours` | `72` | validity in hours |
| `--note` |  | who it is for |
| `--require-2fa` |  | require two-factor authentication |

