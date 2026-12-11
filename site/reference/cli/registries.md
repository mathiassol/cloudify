# cloudify registries

Logins for private container registries (GHCR, Docker Hub, GitLab, self-hosted)

Also: `registry`, `reg`

## cloudify registries add

Add or change a registry login (password or token from the prompt or stdin)

```sh
cloudify registries add <registry> [flags]
```

Examples:

```sh
cloudify registries add ghcr.io --username octocat --test ghcr.io/octocat/app:latest
echo "$TOKEN" | cloudify registries add registry.gitlab.com --username deploy-bot
cloudify registries add docker.io --username me      # Docker Hub: use an access token
cloudify registries add 10.0.0.5:5000 --insecure     # plain-HTTP registry on your network, no login
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--description` |  | note, e.g. what the token is for |
| `--insecure` |  | reach the registry over plain HTTP (only for a registry on your own private network) |
| `--test` |  | check the login against this image before saving |
| `-u`, `--username` |  | registry username (for GitHub: your user; for GitLab deploy tokens: the token's username) |

## cloudify registries ls

List registry logins

```sh
cloudify registries ls
```

## cloudify registries rm

Remove a registry login

```sh
cloudify registries rm <registry>
```

## cloudify registries test

Check that an image can be pulled with the saved login (nothing is downloaded)

```sh
cloudify registries test <image>
```

