# Add servers

This page shows how to add more servers to your cluster with a join command or a provider setup script, how servers on different networks reach each other, and how to remove a server.

Every server you add becomes an equal peer. It receives the cluster's keys, keeps a full copy of the cluster's state, can serve the console and runs pods. There is no main server to protect.

## What the new server needs

The same as your first server (see [Install](/guide/install#requirements)): a fresh Ubuntu 22.04+ or Debian 12+ machine, amd64 or arm64, with systemd, at least 1 GB of RAM and 3 GB of free disk. Servers in one cluster can mix architectures and providers.

The new server needs outbound internet access. It does **not** need to be on the same network as the others, and you do not need to open ports for it to join.

## Add a server with a command

Use this when you can log in to the new server yourself.

In the console:

1. Open **Nodes** and click **Add server**.
2. Choose **Run a command** and click **Copy command**.

With the CLI:

```sh
cloudify nodes add
```

You get a command like this:

```sh
curl -fsSL https://console.example.dev/join/cfy_join_… | sudo bash
```

On a cluster without Cloudflare (LAN mode) the command fetches its script from the server's peer port instead, pinned to that server's key, so nobody on the network can read or change it on the way:

```sh
curl -fsSL --pinnedpubkey 'sha256//…' -k https://192.168.1.10:7443/join/cfy_join_… | sudo bash
```

Run it on the new server as root. It runs the normal installer with the cluster's details filled in, so you see the same checks as on your first server. The server shows up on the **Nodes** page within a minute of finishing.

The command works once and expires after an hour. Keep it private: anyone who runs it adds a server to your cluster.

::: details What happens during a join
The new server creates its own keys and asks the cluster to join, first through the other servers' peer addresses, then through the console address (only when that is HTTPS: a plain-HTTP console would show the join token to anyone on the network). The cluster answers with its keys and certificates, encrypted to the new server's key, and the new server checks that the answer comes from your cluster's certificate authority before trusting it. Then it starts replicating the cluster's state.
:::

## Add servers with a provider setup script

Many hosting providers can run a script while they install a new server. They call it a "custom script", "post-install script" or cloud-init "user data". A setup script makes every server you order with it install Cloudify and join your cluster on its first boot, without you logging in.

In the console:

1. Open **Nodes**, click **Add server** and choose **Provider setup script**.
2. Fill in:
   - **Name**: helps you recognise the script later, for example the provider.
   - **Valid for**: 1, 7, 30 or 90 days.
   - **Servers**: how many servers may use it (1, up to 3, 5 or 10, or no limit).
   - **Ask me to approve each server**: each new server waits until you approve it. Use this when the script is stored somewhere others can read, such as a shared provider account.
3. Click **Create setup script**, then **Copy script**.

With the CLI:

```sh
cloudify nodes add --script --name hetzner --servers 5 --days 30 > setup.sh
cloudify nodes add --script --approve        # each server waits for approval
```

`--days` defaults to 7 (at most 90) and `--servers` to 5 (`-1` for no limit).

Paste the script into your provider's script field when you order or reinstall a server. The [provider guides](/providers/) show where that field is for each provider.

The script works wherever the provider runs it: inside the provider's installer, at first boot, or as cloud-init user data. It only installs a small service, `cloudify-setup`, which waits for the network, downloads the join installer (retrying until it can), installs Cloudify and joins. It runs once and then disables itself.

To follow progress on the new server:

```sh
tail -f /var/log/cloudify-setup.log
journalctl -u cloudify-setup
```

::: tip
You can also paste the setup script into a root shell on a server that is already running. It starts the setup right away.
:::

### Approve servers

When a script requires approval, a new server waits and the **Nodes** page shows **A server wants to join**, with its name, IP and operating system. Click **Approve** or **Deny**.

With the CLI:

```sh
cloudify nodes pending
cloudify nodes approve <id>
cloudify nodes deny <id>
```

### Manage setup scripts

The **Setup scripts** list on the **Nodes** page shows each script's uses and status. Revoke a script from its menu. Servers that already joined stay; new servers that use the script are refused.

```sh
cloudify nodes scripts                  # list scripts
cloudify nodes scripts revoke <id>      # revoke one
```

## Servers on different networks

Servers find each other over a built-in WireGuard mesh (interface `cfymesh`, addresses in `10.88.0.0/16`, UDP port 51820). A server at home, one at a friend's place and a VPS form one cluster without Tailscale or port forwarding. For each pair of servers, the mesh picks the best path it can find:

1. **Direct over LAN** when the servers share a network.
2. **Direct over the internet**: each server learns its public address with STUN, and both sides punch through their NAT. Servers also ask their router for a UPnP port mapping.
3. **Relayed through Cloudflare** when no direct path works, for example behind CGNAT or a strict firewall. Each server gets its own small tunnel (`cfy-<node>.<your-domain>`), and the already-encrypted WireGuard packets ride a WebSocket through it.

The mesh switches paths on its own and moves back to a direct path when one starts working. The **Nodes** page shows each server's current path. Relayed paths are slower, so if you can, allow inbound UDP 51820 on servers with a public IP (see [Providers](/providers/)).

Without Cloudflare, you can set `meshRelayHost` in `/etc/cloudify/cloudifyd.json` to your own HTTPS reverse proxy for the relay.

Pods cannot reach the mesh. See [Networking](/features/networking) for more.

## Labels and placement

Give servers labels so pods can require them, for example `disk=ssd` or `region=eu`. In the console use **Labels…** in a server's menu, or:

```sh
cloudify nodes label server2 disk=ssd region=eu
```

See [Pods](/features/pods) for placement options.

## Remove a server

To take a server out of the cluster for good:

1. **Move its pods away.** In the console, open the server's menu on the **Nodes** page and choose **Move all pods away…**. With the CLI:

   ```sh
   cloudify nodes drain server2 --dry-run   # where each pod would go, and how much data
   cloudify nodes drain server2
   ```

   Draining also cordons the server, so no new pods land on it.

2. **Stop Cloudify on that server:**

   ```sh
   sudo systemctl disable --now cloudifyd
   ```

3. **Remove it from the cluster** from your computer:

   ```sh
   cloudify nodes rm server2
   ```

   This refuses a server that is still online. `--force` removes it anyway.

   Removing a server rotates the cluster's master key, which signs everyone out once. See [Key rotation](/reference/security#key-rotation).

Removing a server is CLI-only today. Pods that were still on it stay listed but cannot run until they are moved.

To stop new pods landing on a server without moving existing ones, use **Stop scheduling new pods** in its menu, or `cloudify nodes cordon server2` (undo with `cloudify nodes uncordon server2`).

::: warning
There is no uninstaller. To use the machine for something else, reinstall its operating system.
:::

A server that is gone for good (a dead disk, a cancelled VPS) can be removed the same way: it is offline, so `cloudify nodes rm` works without `--force`. If its pods had [replication](/features/high-availability), they can start from their copies on another server.
