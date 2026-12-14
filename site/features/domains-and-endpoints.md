# Domains and endpoints

An endpoint gives a pod a public address on your own domain. This page covers connecting Cloudflare, HTTPS and TCP/UDP endpoints, how Cloudify gets traffic to a server at home, direct HTTPS without Cloudflare, the DNS page, endpoint options and access protection.

## Connect Cloudflare

Cloudify manages DNS and HTTPS through your Cloudflare account. The setup wizard asks for an API token when you install. You can add or replace it later in **Settings → General → Cloudflare**.

Create the token in the Cloudflare dashboard with these permissions:

| Scope   | Permission        | Access |
|---------|-------------------|--------|
| Zone    | Zone              | Read   |
| Zone    | DNS               | Edit   |
| Account | Cloudflare Tunnel | Edit   |

Cloudify checks the token and tells you which permission is missing. With the token saved, Cloudify creates one Cloudflare Tunnel for the cluster, and every server runs a connector for it. The console address (for example `console.example.dev`) is set in the same panel.

To use [Cloudflare Access](#cloudflare-access) on endpoints, the token also needs **Account → Access: Apps and Policies → Edit**.

List the domains the token can see:

```sh
cloudify endpoints zones
```

## Add an endpoint

In the console, open **Endpoints** (or a pod's **Endpoints** tab) and choose **Add endpoint**. Pick the pod, the type (**Website (HTTP)**, **TCP** or **UDP**), the subdomain and domain, and the pod port.

From the CLI:

```sh
# A website: https://app.example.dev goes to port 80 of pod web
cloudify endpoints add app.example.dev --pod web --port 80

# A game server on its own port, with an SRV record for Minecraft
cloudify endpoints add mc.example.dev --pod mc --port 25565 --kind tcp --srv minecraft

# A different public port than the pod port
cloudify endpoints add voice.example.dev --pod voice --port 9987 --kind udp --public-port 9988
```

`cloudify endpoints ls` lists endpoints with their state, and `cloudify endpoints rm <id>` removes one together with its DNS records. You can also publish endpoints while deploying an app with `cloudify deploy ... --endpoint mc.example.dev:tcp:25565`.

The endpoint states are:

| State in the console | `ls` state | Meaning |
|---|---|---|
| Active | `active` | Reachable. |
| Setting up | `pending` | DNS is created; the pod's server is still opening the port. |
| Needs port forward | `needs_forward` | No automatic way in was found. See [below](#tcp-and-udp-endpoints). |
| Error | `error` | Something failed; the message says what. |

### If the name already has DNS records

If the hostname already has records in Cloudflare that Cloudify did not create, adding the endpoint fails and lists them. Add `--replace-dns` to remove them and publish the endpoint. Records that something in Cloudify uses (the console, another endpoint, a server's relay) are never replaced.

```sh
cloudify endpoints add app.example.dev --pod web --port 80 --replace-dns
```

## HTTPS endpoints

An HTTP endpoint is served over HTTPS through the Cloudflare Tunnel. Cloudify creates a proxied CNAME record that points the name at the tunnel. You do not open any ports, and it works behind a home router or CGNAT. Cloudflare handles the certificate.

Every server runs a tunnel connector, so the endpoint keeps working when any one server is down. Requests reach the server that runs the pod over the cluster.

### Wildcard domains

A wildcard endpoint serves every name one level below it with one DNS record:

```sh
cloudify endpoints add '*.apps.example.dev' --pod web --port 80
```

`shop.apps.example.dev` and `blog.apps.example.dev` then reach `web`. A name that has its own endpoint wins over the wildcard. Wildcards are for HTTP endpoints on a domain in Cloudflare only. You cannot delete a wildcard while other endpoints are served through it.

A wildcard on the whole domain (`*.example.dev`) catches every name nobody else uses, so it needs permission for all endpoints. The console's own name and the servers' relay names (`cfy-…`) are never served by an endpoint, wildcard or not. Adding a path or a wildcard on a name that other pods already publish needs permission for those pods too.

## TCP and UDP endpoints

TCP and UDP endpoints (game servers, voice servers, databases) do not go through the tunnel. Cloudify creates an unproxied A record for the name and, for TCP with `--srv`, an SRV record. Then the pod's server picks the first way in that works:

1. **Direct.** The server has its own public IP (most VPS and dedicated servers). No forwarding is needed. If it still cannot be reached, check your provider's firewall.
2. **UPnP.** The server asks your home router to forward the port. Shown as `(upnp)` in `cloudify endpoints ls`.
3. **Through another server.** Another online server in the cluster that has a public IP accepts the connections and forwards them to the pod over the mesh. Shown as `(via <server>)`. This works for TCP and UDP.
4. **Manual port forward.** If none of these work, the endpoint shows **Needs port forward** with the exact rule to add on your router, for example "Forward TCP port 25565 on your router to 192.168.1.20:25565".

The easiest fix for a home server without UPnP is to add a small VPS with a public IP to the cluster. It then acts as the gateway. See [Add servers](/guide/add-servers).

Ports 22 (SSH), 53 and 67 (name service and addresses for pods), 7080 and 7443 (Cloudify) and the mesh port (51820) cannot be used as public ports. Public ports only catch traffic addressed to the server itself, never traffic passing through it. When HTTPS without Cloudflare is on, ports 80 and 443 are taken too.

::: tip Private access
You can always reach a pod port privately from your own computer, without any endpoint:

```sh
cloudify forward mc 25565
```

Then connect to `localhost:25565`.
:::

### IPv6

A server with a public IPv6 address also accepts TCP and UDP endpoints on it, and Cloudify publishes an AAAA record next to the A record.

### Dynamic DNS

Every 5 minutes each server checks its public IP. If it changed (common on home connections), Cloudify updates the A records of the TCP and UDP endpoints whose pods run there. Endpoints that needed a port forward or used a gateway are checked again at the same time, so they switch over when a gateway server joins or leaves.

## HTTPS without Cloudflare

You can also let servers with their own public IP serve HTTPS themselves, with free certificates from Let's Encrypt. Use this for domains that are not in Cloudflare, or if you prefer that traffic does not pass through Cloudflare.

Turn it on in **Settings → General → HTTPS without Cloudflare** with **Serve HTTPS directly**. You can give an email address for certificate expiry notices. The panel lists your servers and whether each one answers.

- Every server with a public IP of its own answers on ports 80 and 443. These ports must be free and open in your provider's firewall. A server behind a home router does not answer.
- A certificate is requested on the first visit to a hostname, and only for hostnames that have an endpoint of their own.
- Port 80 answers the certificate challenge and redirects everything else to HTTPS.

How an HTTP endpoint is served once this is on:

- **Domain in Cloudflare:** still through the tunnel, as before.
- **Domain outside Cloudflare:** served directly. The endpoint shows the record to create at your DNS provider, for example "Create an A record for app.example.org pointing at 203.0.113.10". The certificate is issued on the first visit after that.

::: warning
Wildcard endpoints do not work with direct HTTPS, because certificates are issued one name at a time. Use the tunnel for wildcards. HTTPS without Cloudflare has been tested against a test certificate authority, not yet against the real Let's Encrypt.
:::

## Endpoint options

HTTP endpoints have more options. In the console, open the endpoint's menu and choose **Options…**. From the CLI, use `cloudify endpoints set` with the endpoint id or hostname (add `/path` for a path endpoint). The same flags work on `cloudify endpoints add`.

| Option | Console | CLI |
|---|---|---|
| Serve only a path prefix; other endpoints can share the hostname | Path | `--path /api` |
| Remove the prefix before the request reaches the pod | Remove the path before passing the request on | `--strip-path` |
| Send visitors elsewhere instead of to a pod, keeping the path | Redirect to | `--redirect https://example.dev` |
| Redirect plain HTTP to HTTPS | HTTPS only | `--https-only` |
| Add or remove response headers | Response headers | `--header NAME=VALUE` (`NAME=` removes it) |
| Ask for a user name and password | User name, Password | `--user` with `--password` or `--password-stdin`; `--no-password` removes it |
| Only let some addresses in | Allowed addresses | `--allow-ip 203.0.113.0/24` (`--allow-ip ""` clears the list) |
| Cloudflare Access sign-in | Cloudflare Access → Allowed people | `--access ann@example.com`, `--access @example.dev`; `--no-access` removes it |

Examples:

```sh
# /api goes to pod api without the prefix; everything else on the host stays with its own endpoint
cloudify endpoints add shop.example.dev --pod api --port 8080 --path /api --strip-path

# www redirects to the bare domain (no pod needed)
cloudify endpoints add www.example.dev --redirect https://example.dev

# Security header and HTTPS only
cloudify endpoints set shop.example.dev --https-only --header Strict-Transport-Security="max-age=31536000"

# Password, read from a file
cloudify endpoints set shop.example.dev --user ann --password-stdin < pw.txt

# Only one office network may reach the API path
cloudify endpoints set shop.example.dev/api --allow-ip 203.0.113.0/24
```

When several endpoints share a hostname, the longest matching path wins.

TCP and UDP endpoints take only the IP allowlist. Paths, redirects, headers, passwords and Cloudflare Access are for HTTP endpoints.

### Passwords and allowlists

A password needs at least 8 characters. Cloudify stores only a bcrypt hash and slows down repeated wrong guesses from the same address. For requests through the tunnel, the allowlist checks the visitor's real address as reported by Cloudflare.

### Cloudflare Access

With Cloudflare Access, visitors sign in with their email address and a one-time code sent by Cloudflare. Only the listed addresses, or everyone with an address at a listed `@domain`, get through. Cloudify creates the Access application in your Cloudflare account and removes it when you remove the option or the endpoint.

```sh
cloudify endpoints set admin.example.dev --access ann@example.com --access @example.dev
```

Access works only for HTTP endpoints served through the Cloudflare tunnel, and it needs the extra token permission listed [above](#connect-cloudflare). It has been tested against a stand-in for the Cloudflare API, not yet against the real service.

## Check an endpoint

Test an endpoint from your own computer, the way a visitor would:

```sh
cloudify endpoints check mc.example.dev
```

It checks that the name resolves (asking Cloudflare's public DNS directly), warns if your computer still has an old cached answer, and then:

- for HTTP, makes an HTTPS request;
- for TCP, checks the SRV record and opens a connection, and for Minecraft also asks the server for its status and player count;
- for UDP, it cannot test generically, so try it from your client.

If something fails, it prints what the server reports and the `cloudify forward` command for private access.

Cloudify also checks endpoints on its own every 2 minutes and alerts you after 3 failures in a row. See [Health and monitoring](/features/health-and-monitoring#endpoint-monitoring).

## The DNS page

**DNS** in the console shows the records of your Cloudflare domains and who owns each one:

| Owner | Meaning |
|---|---|
| Console | The console's hostname. |
| Endpoint | A record of a live endpoint. |
| Mesh relay | A server's relay hostname (`cfy-<server>.<domain>`), used by the [mesh](/features/networking#how-servers-reach-each-other). |
| Leftover | Created by Cloudify for something that no longer exists. |
| Not Cloudify | Your own records. |

Records owned by the console, a live endpoint or a relay are protected: you remove them by removing what owns them. Leftovers can be cleaned up in one step.

The same from the CLI:

```sh
cloudify dns ls                        # your zones
cloudify dns ls example.dev            # records and their owners
cloudify dns rm example.dev <record-id>
cloudify dns cleanup example.dev       # delete every leftover Cloudify record
```

### Add records

Services outside Cloudify often ask for records of their own: mail (SPF, DKIM, DMARC, an MX), domain verification, a CNAME to a hosted site. Add them with **Add record** on the DNS page, or:

```sh
cloudify dns add example.dev TXT @ "v=spf1 include:_spf.tem.scaleway.com -all"
cloudify dns add example.dev TXT sel._domainkey "v=DKIM1; k=rsa; p=MIIB…"
cloudify dns add example.dev TXT _dmarc "v=DMARC1; p=none"
cloudify dns add example.dev MX @ blackhole.tem.scaleway.com --priority 10
cloudify dns add example.dev CNAME docs mysite.github.io
```

The name is `@` for the domain itself, a label such as `_dmarc`, or a full name. Types are TXT, MX, CNAME, A and AAAA. Records are "DNS only" unless you add `--proxied` (A, AAAA and CNAME only). Adding a record that is already there changes nothing. Quotes around a pasted TXT value are removed. Cloudify does not let you point the console's name, an endpoint's name or a relay name somewhere else.

Records you add show as "Not Cloudify": they are yours, Cloudify never changes them, and `cloudify dns rm` deletes them.

The DNS page and `cloudify dns` need the `settings.manage` permission, because records span the whole domain.

## Permissions

- `endpoints.view` lets someone see endpoints.
- `endpoints.manage` lets someone add, change and remove them.

See [Users and permissions](/features/users-and-permissions).
