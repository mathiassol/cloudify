# cloudify projects

Group pods into projects with environments (production, staging, ...)

Also: `project`, `proj`

## cloudify projects access

Show who can use a project and its environments

```sh
cloudify projects access <project>
```

## cloudify projects create

Create a project

```sh
cloudify projects create <name> [flags]
```

Examples:

```sh
cloudify projects create shop
cloudify projects create shop --env production --env staging
cloudify pods create shop-db --image postgres:16 --project shop --alias db
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--description` |  | description |
| `--env` |  | environment (repeatable; default production) |

## cloudify projects env

Add or remove environments

### cloudify projects env add

Add an environment (optionally copying another one's pods)

```sh
cloudify projects env add <project> <environment> [flags]
```

Examples:

```sh
cloudify projects env add shop staging --from production               # same pods, fresh data
cloudify projects env add shop staging --from production --with-data   # and a copy of the data
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--from` |  | copy the pods of this environment |
| `--with-data` |  | also copy the volumes (each copy runs on the same server as its original) |

### cloudify projects env rm

Remove an environment

```sh
cloudify projects env rm <project> <environment> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--delete-pods` |  | also delete the environment's pods |

## cloudify projects export

Write a project as a project file (YAML) for cloudify apply or Git

```sh
cloudify projects export <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-o`, `--output` |  | file to write (default: stdout) |

## cloudify projects ls

List projects

```sh
cloudify projects ls
```

## cloudify projects restart

Restart every pod of a project

```sh
cloudify projects restart <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env` |  | only this environment |

## cloudify projects rm

Delete a project

```sh
cloudify projects rm <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--delete-pods` |  | also delete the project's pods and their data |

## cloudify projects set

Set shared variables (pods restart to pick them up)

```sh
cloudify projects set <project> KEY=VALUE... [flags]
```

Examples:

```sh
cloudify projects set shop DATABASE_URL=postgres://db/shop
cloudify projects set shop LOG_LEVEL=debug --env staging
cloudify projects set shop LOG_LEVEL --unset --env staging
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env` |  | only this environment (default: all) |
| `--unset` |  | remove the variables |

## cloudify projects share

Give someone access to a project or one environment

```sh
cloudify projects share <project> <user> [flags]
```

```text
Levels:
  viewer     see pods, logs, endpoints and secret names
  developer  also create, change, start and stop pods, use the terminal and files, set secrets and endpoints
  admin      also delete pods, read secret values and share the project
```

Examples:

```sh
cloudify projects share shop ann --level developer
cloudify projects share shop bob --env staging --level admin
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env` |  | only this environment (default: the whole project) |
| `--level` | `developer` | viewer \| developer \| admin |

## cloudify projects show

Show a project's environments, pods and variables

```sh
cloudify projects show <project>
```

## cloudify projects start

Start every pod of a project

```sh
cloudify projects start <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env` |  | only this environment |

## cloudify projects stop

Stop every pod of a project

```sh
cloudify projects stop <project> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env` |  | only this environment |

## cloudify projects unshare

Take away someone's access to a project or environment

```sh
cloudify projects unshare <project> <user> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env` |  | the environment they were given (default: the whole project) |

