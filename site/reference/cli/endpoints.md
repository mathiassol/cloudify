# cloudify endpoints

Publish pods on your domains

Also: `ep`

## cloudify endpoints add

Publish a pod port on a hostname

```sh
cloudify endpoints add <host> [flags]
```

Examples:

```sh
cloudify endpoints add app.example.dev --pod web --port 80
cloudify endpoints add mc.example.dev --pod mc --port 25565 --kind tcp --srv minecraft
cloudify endpoints add shop.example.dev --pod api --port 8080 --path /api --strip-path
cloudify endpoints add www.example.dev --redirect https://example.dev
cloudify endpoints add '*.apps.example.dev' --pod web --port 80   # one DNS record for every name below it
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--access` |  | Cloudflare Access: allow this email or @domain to sign in (repeatable) |
| `--allow-ip` |  | only let this address or network in (repeatable; "" clears the list) |
| `--header` |  | add a response header NAME=VALUE (NAME= removes it; repeatable) |
| `--https-only` |  | redirect plain HTTP to HTTPS |
| `--kind` | `http` | http \| tcp \| udp |
| `--no-access` |  | remove Cloudflare Access |
| `--no-password` |  | remove the password |
| `--password` |  | password visitors must give (at least 8 characters) |
| `--password-stdin` |  | read the password from standard input |
| `--path` |  | serve only this path prefix (other endpoints can share the hostname) |
| `--pod` |  | pod name |
| `--port` |  | pod port |
| `--public-port` |  | public port for tcp/udp (default: same as --port) |
| `--redirect` |  | send visitors to this address instead of a pod (e.g. https://example.dev) |
| `--replace-dns` |  | replace existing DNS records on the hostname that nothing in Cloudify uses |
| `--srv` |  | SRV service name, e.g. minecraft |
| `--strip-path` |  | remove the path prefix before the request reaches the pod |
| `--user` |  | user name visitors must give (with --password) |

## cloudify endpoints check

Test an endpoint from this computer, like a visitor would

```sh
cloudify endpoints check <host>
```

## cloudify endpoints ls

List endpoints

```sh
cloudify endpoints ls [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--pod` |  | filter by pod |

## cloudify endpoints rm

Remove an endpoint (and its DNS)

```sh
cloudify endpoints rm <id>
```

## cloudify endpoints set

Change an HTTP endpoint's options (path, redirect, headers, password, allowlist, Access)

```sh
cloudify endpoints set <id|host[/path]> [flags]
```

Examples:

```sh
cloudify endpoints set shop.example.dev --https-only --header Strict-Transport-Security="max-age=31536000"
cloudify endpoints set shop.example.dev --user ann --password-stdin < pw.txt
cloudify endpoints set shop.example.dev/api --allow-ip 203.0.113.0/24
cloudify endpoints set admin.example.dev --access ann@example.com --access @team.dev
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--access` |  | Cloudflare Access: allow this email or @domain to sign in (repeatable) |
| `--allow-ip` |  | only let this address or network in (repeatable; "" clears the list) |
| `--header` |  | add a response header NAME=VALUE (NAME= removes it; repeatable) |
| `--https-only` |  | redirect plain HTTP to HTTPS |
| `--no-access` |  | remove Cloudflare Access |
| `--no-password` |  | remove the password |
| `--password` |  | password visitors must give (at least 8 characters) |
| `--password-stdin` |  | read the password from standard input |
| `--path` |  | serve only this path prefix (other endpoints can share the hostname) |
| `--redirect` |  | send visitors to this address instead of a pod (e.g. https://example.dev) |
| `--strip-path` |  | remove the path prefix before the request reaches the pod |
| `--user` |  | user name visitors must give (with --password) |

## cloudify endpoints zones

List your Cloudflare domains

```sh
cloudify endpoints zones
```

