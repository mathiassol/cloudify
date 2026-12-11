# Networking

This page explains how your servers reach each other, how pods get their network, how pods in a project find each other by name, and how to make a pod reachable from the whole cluster.

For public addresses on your domain, see [Domains and endpoints](/features/domains-and-endpoints).

## How servers reach each other

Every server joins a private, encrypted WireGuard network called the mesh. It runs inside Cloudify itself (no kernel module or extra tool to install) on a network interface named `cfymesh`. Each server gets a mesh address in `10.88.0.0/16`.

Servers do not need to share a network. A server at home, one at a friend's place and a VPS can form one cluster without Tailscale or port forwarding. The mesh finds a path on its own, in this order:

1. **Direct over LAN** when two servers share a network.
2. **Direct over the internet.** Each server learns its public address with STUN, and both sides send packets at the same time to open a path through their routers (hole punching). A server behind a home router also asks the router for a UPnP mapping of the mesh port.
3. **Relayed through Cloudflare** when no direct path works, for example behind strict NAT or CGNAT. Every server gets its own small Cloudflare tunnel with the hostname `cfy-<server>.<your-domain>`. The already encrypted WireGuard packets travel over a WebSocket through it. Only one server of a pair needs a reachable relay.

The mesh keeps probing and switches back to a direct path when one starts working. Everything between servers uses the mesh: the cluster's own peer connections, replication, moves, and traffic to pods on other servers.

### See the current path

The **Nodes** page in the console shows, for each other server, how this server reaches it ("Direct over LAN", "Direct over the internet" or "Relayed through Cloudflare") and the round-trip time. The API has the details at `GET /api/v1/mesh` (needs the `nodes.view` permission).

### Ports

The mesh uses UDP port 51820. Opening it in a firewall helps servers find a direct path, but it is not required: the relay works without any open ports. See [Ports and paths](/reference/ports-and-paths).

### A relay without Cloudflare

If you do not use Cloudflare, a server can use your own HTTPS reverse proxy as its relay. Set `meshRelayHost` in `/etc/cloudify/cloudifyd.json` to a public HTTPS hostname that reaches the server's HTTP port (`127.0.0.1:7080` by default), then restart Cloudify:

```json
{
  "meshRelayHost": "relay1.example.dev"
}
```

When Cloudflare is connected, Cloudify creates the relay itself and that one is used instead.

## The pod network

Each server has its own pod network: a Linux bridge with a `/24` subnet from `10.89.0.0/16` (for example `10.89.1.0/24` on one server and `10.89.2.0/24` on the next). Each pod gets its own address on it.

- Pods reach the internet through the server (NAT).
- Pods are isolated from each other by default. A pod outside a project cannot talk to other pods.
- Pods cannot reach the mesh.
- Pod addresses are IPv4 only.

A pod with the advanced option `--host-network` uses the server's network instead. See [Advanced options](/features/advanced-options).

## Private project networks

Pods in the same project and environment share a private network that spans every server. They can reach each other on any port, wherever each one runs, over the mesh. Pods of other projects, and other environments of the same project, cannot reach them.

Each pod can find the others by name. Cloudify runs a small name service on every server's pod bridge, and project pods use it. A pod named `db` in the project `shop` is reachable from the other pods of `shop` as:

- `db`
- `db.shop.internal`
- any alias you gave it, for example a compose service name

Names of other projects do not resolve. Every other name is passed on to the server's own DNS resolvers.

```sh
# Put two pods in the project "shop"; the app reaches the database as "db"
cloudify pods create db --image postgres:17 --project shop -e POSTGRES_PASSWORD=change-me --volume data:/var/lib/postgresql/data
cloudify pods create web --image ghcr.io/example/shop:latest --project shop --env DATABASE_HOST=db
```

`--env-name` picks the environment (the default is `production`), and `--alias` adds extra names:

```sh
cloudify pods create pg --image postgres:17 --project shop --env-name staging --alias db -e POSTGRES_PASSWORD=change-me
```

Compose stacks become projects, and their services keep their names, so they find each other the same way they do under Docker. See [Compose and projects](/features/compose-and-projects).

VM pods in a project use the project's name service too. This has not been covered by an end-to-end test yet.

## Cluster services

Some pods should be reachable by every pod and every server, for example a private container registry or a package cache. Mark such a pod as a cluster service:

```sh
cloudify pods create registry --image registry:2 --port 5000 --volume data:/var/lib/registry --cluster-service
```

In the console, turn on **Cluster service** in the **Placement** section of the pod's settings.

The pod is then reachable as `registry.cluster.internal` from:

- every pod on every server, in a project or not;
- every server itself when it pulls images, so pods on any server can use an image such as `registry.cluster.internal:5000/myapp:latest`.

A registry without TLS must be added as a plain-HTTP registry first. See [Registries](/features/registries).

Traffic to a cluster service on another server travels over the mesh. Turn it off again with `--cluster-service=false` on `cloudify pods edit`.

::: warning
A cluster service can be reached by every pod in the cluster. Only mark pods that are meant to be shared, and protect them with their own login where they have one.
:::

## Private access from your computer

To reach a pod port from your own computer without a public endpoint, use `cloudify forward`:

```sh
cloudify forward mc 25565          # localhost:25565 reaches port 25565 of pod mc
cloudify forward db 5433:5432      # localhost:5433 reaches port 5432 of pod db
```

`--address 0.0.0.0` shares the forwarded port with your local network. The default is `127.0.0.1`.

## IPv6

- A server with a public IPv6 address accepts [TCP and UDP endpoints](/features/domains-and-endpoints#ipv6) on it, and Cloudify publishes an AAAA record next to the A record.
- Direct HTTPS servers also get an AAAA record when they have a public IPv6 address.
- Inside the cluster, pods and the mesh use IPv4 only. A name lookup for an AAAA record of a project name returns no address.

::: details Not done yet
- Kernel forwarding (DNAT) for IPv6 endpoints and for endpoints with an IP allowlist. They work, but through a slower relay in user space.
- UDP endpoints of a pod with several copies go to the original copy only.
:::
