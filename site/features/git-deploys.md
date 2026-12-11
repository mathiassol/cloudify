# Git deploys

Connect a Git repository and Cloudify clones it, builds it on one of your servers and runs it as a [project](/features/compose-and-projects). Pushes can deploy automatically, every pull request can get its own preview, and you can roll back to an earlier build in seconds.

It works with GitHub, GitLab, Gitea, Forgejo and any other Git server.

## Connect a repository

### In the console

Open **Git** and click **Connect repository**.

| Field | What to enter |
|---|---|
| **Repository** | The `https://` address, or `git@host:owner/repo.git` for a private repository with a deploy key |
| **Name** | Becomes the project name |
| **Branch** | Leave empty for the repository's default branch |
| **Access** | **Public repository**, or **Private: access token** with a username and a read-only token |
| **Build** | How to build (see below). **Detect** works for most repositories |
| **Folder** | Build from a folder of a monorepo, for example `apps/web` |
| **Port** | The port the app listens on |
| **Health check path** | For example `/health`. Without one, Cloudify checks that the port accepts connections |
| **Environment variables** | `KEY=VALUE`, one per line. For a compose file they fill its `${VARIABLES}` |
| **Server** | Where it builds and first runs. Images are copied to every server |

Cloudify then builds and deploys the newest commit.

### With the CLI

```sh
cloudify repos add web https://github.com/me/web --port 3000
cloudify repos add web https://github.com/me/web --port 3000 --health-path /health --follow
cloudify repos add shop https://gitlab.com/me/shop --auth token --user oauth2 --env-var NODE_ENV=production
cloudify repos add stack git@github.com:me/stack.git --auth ssh --kind compose
```

| Flag | Meaning |
|---|---|
| `--branch` | Branch to deploy (default: the repository's default branch) |
| `--auth` | `none` (public), `token` (reads the token from the prompt or stdin) or `ssh` (a deploy key) |
| `--user` | Username for token auth (GitLab: `oauth2` or the token's name) |
| `--kind` | `auto`, `dockerfile`, `compose`, `railpack` or `config` |
| `--path` | The Dockerfile or compose file in the repository |
| `--context` | Folder to build (default: the repository root) |
| `--port` | Port the app listens on (single-image apps) |
| `--health-path` | HTTP path for the health check (default: a TCP check on `--port`) |
| `--env-var KEY=VALUE` | Environment variable; also fills `${VARIABLES}` in a compose file (repeatable) |
| `--build-arg KEY=VALUE` | Build argument (repeatable) |
| `--memory` | Memory limit in MB (single-image apps) |
| `--node` | Server that builds and runs it (default: the one you are connected to) |
| `--env-name` | Project environment (default `production`) |
| `--no-deploy` | Connect without deploying |
| `--follow` | Stream the build log until it finishes |
| `--auto-deploy`, `--previews`, `--preview-host` | See [Push to deploy](#push-to-deploy) and [Pull request previews](#pull-request-previews) |

### Private repositories

- **Access token**: create a read-only token on your Git host and choose **Private: access token** (`--auth token`). Tokens are stored encrypted.
- **Deploy key**: use the SSH address (`git@github.com:me/app.git`). Cloudify generates a key and shows the public half. Add it to the repository as a deploy key (read access is enough), then click **I added it** or run `cloudify repos deploy <name>`.

## How it is built

With **Detect** (`--kind auto`), Cloudify looks in the build folder for, in this order:

1. a `Dockerfile`: one image, built with BuildKit;
2. a compose file (`compose.yaml`, `compose.yml`, `docker-compose.yaml` or `docker-compose.yml`): services with `build:` are built, the others use their image;
3. neither: [Railpack](https://railpack.com) detects the language (Node.js, Python, Go and others) and builds an image without a Dockerfile.

You can also choose **Dockerfile**, **Compose file** or **No Dockerfile: detect the language** yourself.

Each server keeps a build cache, so later builds are faster. Built images stay in your cluster: they are copied to every server, so the app can run or move anywhere without a registry. The images of the last five good deploys are kept for rollbacks.

A compose repository runs through the [compose import](/features/compose-and-projects#docker-compose), with the files next to the compose file (env files, configs, mounted folders) included.

The kind `config` does not build anything: it applies a project file on every push (GitOps). See [Config as code](/features/config-as-code).

## What runs

The app runs as a project with the repository's name. A Dockerfile or Railpack app is one pod, named `<name>-app`. It gets a health check on its port (TCP, or HTTP with a health check path) with a two-minute grace period for slow starts.

To make it public, add an endpoint to the pod (see [Domains and endpoints](/features/domains-and-endpoints)). Deploys keep the endpoint pointed at the live version.

## Deploys, logs and history

The repository's page lists its **Deploys**: commit, message, state and what triggered it. Click one to see its **Build log**.

```sh
cloudify repos ls
cloudify repos deploy web                 # deploy the newest commit now
cloudify repos deploy web --branch fix-x  # another branch, this time only
cloudify repos deploys web                # history
cloudify repos logs web --follow          # build log of the newest deploy
cloudify repos cancel web <deploy>        # stop a queued or running deploy
cloudify repos show web
```

A deploy goes through `queued`, `cloning`, `building` and `deploying`, and ends `live`, `failed` or `cancelled`. An older live deploy becomes `superseded` when a newer one takes over.

## Zero-downtime deploys

For a single-image app without volumes, a deploy:

1. starts the new version next to the old one;
2. waits until it runs and passes its health check;
3. switches the endpoints to it;
4. gives requests in flight ten seconds, then stops the old version.

If the new version does not become healthy, the deploy fails and the old version keeps serving. A deploy waits up to 15 minutes.

Apps with volumes, and compose stacks, update in place: their pods restart with the new image, so there is a short interruption. Compose services without volumes get a temporary copy that serves while they restart (see [High availability](/features/high-availability)).

## Roll back

On the repository's page, click **Roll back** next to an earlier deploy, or:

```sh
cloudify repos deploys web
cloudify repos rollback web <deploy> --follow
```

A rollback runs the earlier deploy's images again: nothing is cloned or rebuilt, so it takes seconds. Apps without volumes switch over without downtime. You can roll back to any of the last five good deploys.

A rollback changes the code, not the data. If a deploy changed your database, restore a [snapshot or backup](/features/backups) as well.

## Push to deploy

To deploy on every push to the branch:

1. On the repository's page, under **Push to deploy and previews**, switch on **Deploy on every push** (or `cloudify repos set web --auto-deploy on`).
2. Cloudify shows a webhook **URL** and **Secret** (also `cloudify repos hook web`).
3. Add the webhook in your repository's settings on the Git host, with the push event. For previews, also send pull request (merge request) events.

The URL looks like `https://console.example.dev/api/v1/hooks/repos/web`. Cloudify checks the secret on every call: the signature from GitHub, Gitea and Forgejo, the token header from GitLab, or a `?secret=` in the URL for other hosts. The webhook needs a console that the Git host can reach.

### Commit statuses

Cloudify marks each commit pending, success or failure on the Git host. Repositories connected with a token use that token. With a deploy key, add a token that may set commit statuses:

```sh
cloudify repos set web --status-token <token>
```

or use **Token for commit statuses** on the repository's page.

## Pull request previews

With previews on, each pull request gets its own environment, `pr-<number>`, in the project. It is deployed when the pull request opens or gets new commits, and removed (pods, endpoints and images) when it is closed or merged.

```sh
cloudify repos set web --previews on --preview-host "pr-{n}.web.example.dev"
```

In the console: **Preview every pull request** and **Preview address**. The address must contain `{n}`, the pull request number, and use a domain set up in Cloudify. Each preview then gets an HTTPS endpoint, such as `https://pr-42.web.example.dev`, shown on its deploy. Without a preview address, previews still deploy but get no public address.

::: warning
Pull requests from forks are never deployed: their code would run with your repository's settings and secrets.
:::

## Change or disconnect

```sh
cloudify repos set web --branch main --port 8080 --health-path /healthz
cloudify repos rm web                  # disconnect; the pods keep running
cloudify repos rm web --delete-pods    # also delete its pods and their data
```

In the console, the repository's page has **Deploy now**, **Project** and **Disconnect**.

## Permissions

Connecting a repository, deploying and rolling back need **Create pods** (`pods.create`). Seeing repositories and deploys needs **View pods**, and build logs need **Read logs**.

Deploys run with the permissions of the person who connected the repository, checked at the time of each deploy. If that person is removed or disabled, deploys stop until someone edits the repository to take it over.

## Not there yet

- Connecting a GitHub, GitLab or Gitea account once and picking repositories from a list. Today you paste the address, and add the webhook and deploy key by hand.
- The preview's address posted on the pull request.
- Previews of pull requests from forks after someone approves them.
- Zero-downtime deploys for apps and services with volumes: they restart in place.
