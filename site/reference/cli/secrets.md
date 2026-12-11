# cloudify secrets

Manage secrets (global, machine, project or pod scope)

## cloudify secrets ls

List secrets (names only)

```sh
cloudify secrets ls [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--scope` |  | filter: global \| machine \| project \| pod |
| `--target` |  | filter: pod name, node id or project[/environment] |

## cloudify secrets reveal

Print a secret value

```sh
cloudify secrets reveal <id>
```

## cloudify secrets rm

Delete a secret

```sh
cloudify secrets rm <id>
```

## cloudify secrets set

Create or update a secret (value from --value or stdin)

```sh
cloudify secrets set <NAME> [flags]
```

Examples:

```sh
cloudify secrets set DB_PASSWORD --scope pod --target api --value 's3cret'
cloudify secrets set STRIPE_KEY --scope project --target shop/production
cat key.pem | cloudify secrets set TLS_KEY --scope global
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--description` |  | description |
| `--scope` | `global` | global \| machine \| project \| pod |
| `--target` |  | pod name (scope pod), node id (scope machine), or project or project/environment (scope project) |
| `--value` |  | secret value (omit to read stdin) |

