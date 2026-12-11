# cloudify apps

The app catalog: deploy ready-made apps (Nextcloud, Immich, Vaultwarden, ...)

Also: `app`, `catalog`

## cloudify apps deploy

Deploy an app from the catalog as a project

```sh
cloudify apps deploy <app> [flags]
```

Examples:

```sh
cloudify apps deploy vaultwarden -p vault --var DOMAIN=https://vault.example.com
cloudify apps deploy nextcloud -p cloud --var TRUSTED_DOMAINS=cloud.example.com
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--env-name` |  | project environment (default production) |
| `--node` |  | server for the pods (default: automatic) |
| `-p`, `--project` |  | project name (default: the app's id) |
| `--var` |  | set a variable: NAME=VALUE (repeatable) |

## cloudify apps ls

List catalog apps

```sh
cloudify apps ls [search] [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--category` |  | only this category |

## cloudify apps show

Show an app: what it needs, its variables and its compose file

```sh
cloudify apps show <app>
```

## cloudify apps sources

Community catalogs added by Git URL

Also: `source`, `catalogs`

### cloudify apps sources add

Add a community catalog (a Git repository with apps/&lt;id&gt;/app.yaml)

```sh
cloudify apps sources add <https-url> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--name` |  | name shown in the catalog |
| `--ref` |  | branch or tag (default: the default branch) |

### cloudify apps sources ls

List community catalogs

```sh
cloudify apps sources ls
```

### cloudify apps sources rm

Remove a community catalog (deployed apps stay)

```sh
cloudify apps sources rm <id>
```

### cloudify apps sources sync

Fetch a community catalog again now

```sh
cloudify apps sources sync <id>
```

