# cloudify repos

Deploy apps from Git repositories (Dockerfile, compose file, or detected)

Also: `repo`, `git`

## cloudify repos add

Connect a Git repository and deploy it

```sh
cloudify repos add <name> <repository-url> [flags]
```

```text
Connects a repository and deploys its newest commit. Cloudify builds it from a Dockerfile,
from a compose file (services with build: are built), or detects the language when there is
neither (Railpack). The app runs as a project named <name>.

Private repositories: --auth token reads an access token from the prompt or stdin;
--auth ssh generates a deploy key to add to the repository (read-only is enough).

GitOps: --kind config applies a project file (cloudify.yaml, or --path) on every push
instead of building, with your permissions at that time. --prune also deletes what the
file leaves out.
```

Examples:

```sh
cloudify repos add web https://github.com/me/web --port 3000
cloudify repos add shop https://gitlab.com/me/shop --auth token --user oauth2 --env-var NODE_ENV=production
cloudify repos add stack git@github.com:me/stack.git --auth ssh --kind compose
cloudify repos add shop-config https://github.com/me/infra --kind config --path shop.cloudify.yaml --auto-deploy
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--auth` | `none` | none \| token \| ssh |
| `--auto-deploy` |  | deploy on every push to the branch (add the webhook it prints to the repository) |
| `--branch` |  | branch to deploy (default: the repository's default branch) |
| `--build-arg` |  | build argument KEY=VALUE (repeatable) |
| `--context` |  | folder to build (default: the repository root) |
| `--env-name` |  | project environment (default production) |
| `--env-var` |  | environment variable KEY=VALUE (also fills ${VARIABLES} in a compose file; repeatable) |
| `--follow` |  | stream the build log until it finishes |
| `--health-path` |  | HTTP path for the health check (default: a TCP check on --port) |
| `--kind` | `auto` | auto \| dockerfile \| compose \| railpack \| config (a project file: GitOps) |
| `--memory` |  | memory limit in MB (single-image apps) |
| `--no-deploy` |  | connect without deploying |
| `--node` |  | server that builds and runs it (default: the one you are connected to) |
| `--path` |  | Dockerfile or compose file in the repository |
| `--port` |  | port the app listens on (single-image apps) |
| `--preview-host` |  | address for previews, with {n} for the pull request number, e.g. pr-{n}.app.example.com |
| `--previews` |  | give every pull request its own temporary environment pr-&lt;n&gt; |
| `--prune` |  | config: delete the project's pods and endpoints the file leaves out |
| `--user` |  | username for token auth (GitLab: oauth2 or the token's name) |

## cloudify repos cancel

Stop a queued or running deploy

```sh
cloudify repos cancel <name> <deploy>
```

## cloudify repos deploy

Deploy the newest commit now

```sh
cloudify repos deploy <name> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--branch` |  | deploy another branch this time |
| `-f`, `--follow` |  | stream the build log until it finishes |

## cloudify repos deploys

List a repository's deploys

```sh
cloudify repos deploys <name>
```

Also: `history`

## cloudify repos hook

Show the webhook for push to deploy and previews

```sh
cloudify repos hook <name>
```

## cloudify repos logs

Show a deploy's build log (default: the newest)

```sh
cloudify repos logs <name> [deploy] [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-f`, `--follow` |  | keep streaming until the deploy finishes |

## cloudify repos ls

List connected repositories

```sh
cloudify repos ls
```

## cloudify repos rm

Disconnect a repository

```sh
cloudify repos rm <name> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--delete-pods` |  | also delete the pods it deployed, with their data |

## cloudify repos rollback

Run an earlier deploy's build again (no rebuild; the last 5 good deploys are kept)

```sh
cloudify repos rollback <name> <deploy> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-f`, `--follow` |  | stream the log until it finishes |

## cloudify repos set

Change a repository's settings

```sh
cloudify repos set <name> [flags]
```

Examples:

```sh
cloudify repos set web --auto-deploy on
cloudify repos set web --previews on --preview-host "pr-{n}.web.example.com"
cloudify repos set web --status-token TOKEN   # report commit statuses (deploy-key repositories)
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--auto-deploy` |  | on \| off: deploy on every push to the branch |
| `--branch` |  | branch to deploy |
| `--health-path` |  | HTTP health check path |
| `--port` |  | port the app listens on |
| `--preview-host` |  | address for previews with {n}, e.g. pr-{n}.app.example.com |
| `--previews` |  | on \| off: an environment per pull request |
| `--status-token` |  | API token that may set commit statuses (empty removes it) |

## cloudify repos show

Show a repository's settings

```sh
cloudify repos show <name>
```

