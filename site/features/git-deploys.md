# Git deploys

Connect a Git repository and Cloudify clones it, builds it on one of your servers and runs it as a [project](/features/compose-and-projects). Pushes can deploy automatically, every pull request can get its own preview, and you can roll back to an earlier build in seconds.

It works with GitHub, GitLab, Gitea, Forgejo and any other Git server.

## Connect an account

Connect your Git host once. Then you pick repositories from a list, and Cloudify sets up the rest: it clones with the account, adds the webhook, reports commit statuses and posts each preview's address on its pull request. There is no deploy key or webhook to copy.

Open **Git**. The **Accounts** panel is under the repositories.

### GitHub

1. Click **Connect GitHub**. To create the app in an organization, enter its name (you must be an owner). For GitHub Enterprise Server, enter its address under **GitHub Enterprise Server**.
2. Click **Continue on GitHub**. GitHub shows the app Cloudify asks for. Click **Create GitHub App**.
3. Back in Cloudify, click **Install on GitHub**. Choose the repositories Cloudify may deploy, then click **Install**.
4. GitHub brings you back to the Git page. The account is listed under **Accounts**.

Cloudify creates its own private GitHub App in your account. It may read code and metadata, set commit statuses and comment on pull requests. To add repositories later, click **Choose repositories** next to the account.

GitHub sends pushes and pull requests to the console's public address. Without one, GitHub cannot reach your cluster: you can still pick repositories and deploy them with **Deploy now**, but pushes do not deploy by themselves. The console says so. Set a public address first if you want push to deploy.

### GitLab, Gitea and Forgejo

Click **Add GitLab, Gitea or Forgejo account**. Choose the host, enter its address and paste an access token:

| Host | Token |
|---|---|
| GitLab | A personal access token with the `api` scope |
| Gitea, Forgejo | An access token with `write:repository`, `write:issue` (for preview comments) and `read:user`; add `read:organization` to list your organizations' repositories |

The token is stored encrypted. Cloudify checks it right away. The address must use `https://`, except for a server on your own network: there plain `http://` works, but the token then travels unencrypted. Cloudify never sends the token to its own servers, link-local or cloud metadata addresses.

The Git host calls Cloudify for pushes and pull requests. By default it uses the console's public address. If the console has none, or the Git host is on your own network, enter the address the Git host reaches Cloudify at under **Webhook address**, for example `http://192.168.1.10:7080`.

If the Git host itself runs as a pod in Cloudify, it cannot use that address: pods cannot connect to the servers they run on. Give the console a public address, or use the address of a server that does not run the Git host's pod.

With the CLI:

```sh
cloudify repos accounts add --provider gitlab --token-stdin < token.txt
cloudify repos accounts add --provider forgejo --url https://codeberg.org
cloudify repos accounts add --provider gitea --url http://git.lan:3000 --hook-url http://192.168.1.10:7080
cloudify repos accounts ls
cloudify repos accounts repos <account>     # the repositories it reaches
cloudify repos accounts connect-github      # prints the console page to open
```

### Remove an account

Click the trash icon next to it, or run `cloudify repos accounts rm <account>`. Disconnect the repositories added from it first. For GitHub, also delete the app on GitHub afterwards (Cloudify shows where).

## Connect a repository

### In the console

Open **Git** and click **Connect repository**.

With an account, choose **From an account**, pick the account and search for the repository. **Deploy on every push** is on by default. Cloudify adds the webhook to the repository for you.

Otherwise choose **By address**:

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
cloudify repos add --account <account> --repo me/web --port 3000 --auto-deploy
cloudify repos add web https://github.com/me/web --port 3000
cloudify repos add web https://github.com/me/web --port 3000 --health-path /health --follow
cloudify repos add shop https://gitlab.com/me/shop --auth token --user oauth2 --env-var NODE_ENV=production
cloudify repos add stack git@github.com:me/stack.git --auth ssh --kind compose
```

| Flag | Meaning |
|---|---|
| `--account`, `--repo` | Add `owner/name` from a connected account. The name defaults to the repository's |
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

A deploy goes through `queued`, `cloning`, `building` and `deploying`, and ends `live`, `failed` or `cancelled`. An older live deploy becomes `superseded` when a newer one takes over. A pull request from a fork waits in `awaiting-approval` (see [Pull requests from forks](#pull-requests-from-forks)).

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

To deploy on every push to the branch, switch on **Deploy on every push** on the repository's page, under **Push to deploy and previews** (or `cloudify repos set web --auto-deploy on`).

A repository added from an account is ready: the account set up the webhook. Otherwise add the webhook by hand:

1. Cloudify shows a webhook **URL** and **Secret** (also `cloudify repos hook web`).
2. Add the webhook in your repository's settings on the Git host, with the push event. For previews, also send pull request (merge request) events.

The URL looks like `https://console.example.dev/api/v1/hooks/repos/web`. Cloudify checks the secret on every call: the signature from GitHub, Gitea and Forgejo, the token header from GitLab, or a `?secret=` in the URL for other hosts. The webhook needs a console that the Git host can reach.

### Commit statuses

Cloudify marks each commit pending, success or failure on the Git host. Repositories added from an account, or connected with a token, use those. With a deploy key, add a token that may set commit statuses:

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

For a repository added from an account, Cloudify also posts the preview's address as a comment on the pull request. Later pushes update that same comment.

### Pull requests from forks

A pull request from a fork never builds by itself: its code would run with your repository's settings and environment variables. Instead, its deploy waits in **Awaiting approval**.

1. Look at the commit on the Git host.
2. On the repository's page, click **Approve** next to the deploy (or `cloudify repos approve web <deploy>`).
3. Cloudify builds exactly that commit and deploys the preview.

Each new push to the pull request needs a new approval. An approved commit that has not started yet is cancelled when a newer one arrives. Approving needs the same permission as deploying.

## Change or disconnect

```sh
cloudify repos set web --branch main --port 8080 --health-path /healthz
cloudify repos rm web                  # disconnect; the pods keep running
cloudify repos rm web --delete-pods    # also delete its pods and their data
```

In the console, the repository's page has **Deploy now**, **Project** and **Disconnect**.

## Permissions

Connecting a repository, deploying, rolling back and approving need **Create pods** (`pods.create`). Seeing repositories and deploys needs **View pods**, and build logs need **Read logs**.

Accounts reach every repository they can, so connecting, listing and removing them needs **Create pods** on everything (`*`). Every change to an account is in the audit log.

Deploys run with the permissions of the person who connected the repository, checked at the time of each deploy. If that person is removed or disabled, deploys stop until someone edits the repository to take it over.

## Not there yet

- Signing in to GitLab, Gitea or Forgejo with OAuth instead of pasting an access token.
- Zero-downtime deploys for apps and services with volumes: they restart in place.
