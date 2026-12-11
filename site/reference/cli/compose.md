# cloudify compose

Run a Docker Compose file: each service becomes a pod in a project

## cloudify compose down

Remove a stack (and with --delete-pods its pods and data)

```sh
cloudify compose down <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--delete-pods` |  | also delete the pods and their data |
| `--env-name` |  | environment (default production) |

## cloudify compose ls

List compose stacks

```sh
cloudify compose ls
```

## cloudify compose preview

Show what a compose file becomes, without changing anything

```sh
cloudify compose preview [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env-name` |  | project environment (default production) |
| `-f`, `--file` | `compose.yaml` | compose file |
| `--node` |  | server for new pods (default: automatic) |
| `-p`, `--project` |  | project (default: the file's name: or its folder) |
| `--var` |  | set a ${VARIABLE}: KEY=VALUE (repeatable) |

## cloudify compose show

Show a stack's services and how they are doing

```sh
cloudify compose show <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env-name` |  | environment (default production) |

## cloudify compose up

Create or update the pods of a compose file

```sh
cloudify compose up [flags]
```

Examples:

```sh
cloudify compose up                                 # compose.yaml in this folder
cloudify compose up -f immich/docker-compose.yml -p photos
cloudify compose up --env-name staging --var DB_PASSWORD=...
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env-name` |  | project environment (default production) |
| `-f`, `--file` | `compose.yaml` | compose file |
| `--node` |  | server for new pods (default: automatic) |
| `-p`, `--project` |  | project (default: the file's name: or its folder) |
| `--remove-missing` |  | delete pods of services that are no longer in the file |
| `--var` |  | set a ${VARIABLE}: KEY=VALUE (repeatable) |

