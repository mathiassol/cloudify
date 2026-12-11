# Private registries

Pods pull public images without a login. To run private images from GHCR, Docker Hub, GitLab or your own registry, save the registry's login once. Cloudify encrypts it, shares it with every server, and uses it whenever a pod's image comes from that registry.

## Add a login

### In the console

Open **Settings → Registries** and add a login:

| Field | What to enter |
|---|---|
| **Registry** | The host part of the image name: `ghcr.io`, `docker.io`, `registry.gitlab.com`, `registry.example.com:5000` |
| **Username** | Your user name, or the token's user name |
| **Password or access token** | Use a token with read access where the registry offers one |
| **Note** | Optional, for example what the token is for and when it expires |
| **Check with an image** | Optional. Cloudify asks the registry for this image with the login before saving. Nothing is downloaded |

### With the CLI

The password or token is read from a hidden prompt or from stdin, so it does not end up in your shell history.

```sh
cloudify registries add ghcr.io --username octocat --test ghcr.io/octocat/app:latest
echo "$TOKEN" | cloudify registries add registry.gitlab.com --username deploy-bot
cloudify registries add docker.io --username me
```

| Flag | Meaning |
|---|---|
| `-u`, `--username` | Registry username (GitHub: your user; GitLab deploy tokens: the token's username) |
| `--test <image>` | Check the login against this image before saving. If the check fails, nothing is saved |
| `--description` | A note |
| `--insecure` | Plain HTTP, for a registry on your own private network (see below) |

Running `add` again for the same registry changes the login. Leave the password empty to keep the saved one.

## Which login for which registry

| Registry | Host | Login |
|---|---|---|
| GitHub Container Registry | `ghcr.io` | Your GitHub user and a token with permission to read packages |
| Docker Hub | `docker.io` | Your Docker Hub user and an access token |
| GitLab | `registry.gitlab.com` (or your GitLab's registry host) | A deploy token's username and the token |
| Your own registry | `registry.example.com:5000` | Whatever the registry uses |

The host is the part of the image name before the first `/`: for `ghcr.io/me/app:1` it is `ghcr.io`. Images without a host, such as `nginx` or `me/app`, come from Docker Hub.

## Check an image

```sh
cloudify registries test ghcr.io/me/app:1
```

Or **Check an image** on the Registries tab. Cloudify asks the registry for the image the way a pod would, with the saved login if there is one, and says whether pods can pull it. Nothing is downloaded.

## List and remove

```sh
cloudify registries ls
cloudify registries rm ghcr.io
```

Pods that are already running keep running when you remove a login. The next pull of a private image from that registry will fail.

## A registry on your own network

A registry that runs on your private network without TLS can be marked **Plain HTTP, no TLS** (`--insecure`). It then needs no login:

```sh
cloudify registries add 10.0.0.5:5000 --insecure
```

::: warning
Use plain HTTP only on a network you control. A login, if you set one, is then sent unencrypted. `docker.io`, `ghcr.io`, `quay.io` and `registry.gitlab.com` always use HTTPS.
:::

To run your own registry as a pod that every server can pull from, make it a cluster service (`--cluster-service`). It is then reachable as `<name>.cluster.internal` from every pod and every server's image pulls. See [Networking](/features/networking).

## Where logins are used

- Every server uses the logins when it pulls a pod's image, so a pod can start or move anywhere.
- [Image updates](/features/image-updates) use them to check registries for newer images.
- Images built by [Git deploys](/features/git-deploys) stay inside the cluster and need no registry.

## Permission

Everything on this page, including the list and image checks, needs **Cluster settings** (`settings.manage`). Passwords and tokens are never shown again after saving; the list shows the registry, the username and the note.
