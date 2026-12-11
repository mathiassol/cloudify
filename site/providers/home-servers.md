# Home servers

This page covers running Cloudify at home: on an old PC, a mini PC or a Raspberry Pi, behind a home router. It explains the hardware notes, how websites reach you without port forwarding, how routers, UPnP and dynamic DNS fit in, and what to do behind CGNAT. Read [Choosing a provider](/providers/) first for the general requirements.

## Hardware

### PCs and mini PCs

Any x86_64 machine that can run Ubuntu 22.04+ or Debian 12+ works. Install the server edition of either, without a desktop, and then run the [one-line install](/guide/install).

- **VM pods** need hardware virtualization. It is often turned off in the BIOS or UEFI settings, under a name such as Intel VT-x, AMD-V or SVM. Turn it on before installing; the installer reports whether it found it.
- **Disk**: use an SSD. Databases, image pulls and builds are slow on spinning disks.
- **Network**: use a wired connection if you can.
- **Power**: set the BIOS to power the machine back on after a power cut, so it rejoins the cluster on its own.

### Raspberry Pi and other ARM boards

Cloudify runs on arm64 boards such as the Raspberry Pi 4 and 5. Some things to watch:

- **Use a 64-bit OS.** The installer refuses 32-bit systems. Raspberry Pi OS (64-bit), Ubuntu Server for Raspberry Pi and Debian all work.
- **Raspberry Pi OS: enable the memory cgroup.** Cloudify needs it to limit pod memory, and Raspberry Pi OS does not turn it on by default. Add `cgroup_memory=1 cgroup_enable=memory` to the end of the single line in `/boot/firmware/cmdline.txt` (keep it all on one line), then reboot. Afterwards, `cat /sys/fs/cgroup/cgroup.controllers` should include `memory`. The installer checks this and tells you if it is missing.
- **Raspberry Pi 5 and 16K pages.** Raspberry Pi OS on a Pi 5 boots a kernel with 16K memory pages. Some images do not work with it, for example programs built with older versions of the jemalloc memory allocator; they crash at start. `getconf PAGESIZE` prints `16384` on this kernel. If a pod fails like this, add `kernel=kernel8.img` to `/boot/firmware/config.txt` and reboot to use the kernel with 4K pages.
- **Use an SSD, not an SD card.** SD cards are slow and wear out under the constant small writes of databases and logs. Boot from USB or NVMe storage, or at least put `/var/lib/cloudify` on an SSD.
- **Check images for arm64.** Many images are built for amd64 only and do not run on a Pi. Image pages on Docker Hub and GHCR list their architectures.
- **VM pods**: the installer reports whether the board offers hardware virtualization. Containers work either way.

## Websites without port forwarding

With Cloudflare connected, the console and every website endpoint go through Cloudflare Tunnel. Your server opens the connection outwards, so you do not forward any port on your router and your home IP address does not appear in DNS for them. This works behind any router, including CGNAT.

If you choose LAN-only mode during setup, the console is reachable only at `http://<server-ip>:7080` on your home network. You can connect Cloudflare later under **Settings → General**.

::: tip
Give the server a fixed address on your network, for example with a DHCP reservation in your router. Port forwards and the LAN-only console address then keep working after a reboot.
:::

## TCP and UDP endpoints: routers and UPnP

Game servers and other TCP or UDP endpoints need a port that the internet can reach. On a home server, Cloudify tries these in order:

1. **UPnP.** Cloudify asks your router to open the port and forward it to the server. If the router allows it, the endpoint shows **Opened on router (UPnP)** and works right away. Most routers have UPnP as a setting; some have it off by default.
2. **A gateway server.** If UPnP does not work and another server in your cluster has a public IP (a small VPS is enough), that server accepts the connections and forwards them over the mesh to your home server. Players connect to the VPS's address; DNS points there.
3. **A manual port forward.** If neither works, the endpoint shows **Needs port forward**, with the exact rule to add, for example "Forward TCP port 25565 on your router to 192.168.1.20:25565". Add it in your router's settings (often under "Port forwarding", "NAT" or "Virtual servers").

Meanwhile you and your friends can play privately with `cloudify forward`, which needs no port at all:

```sh
cloudify forward mc 25565    # then connect to localhost:25565
```

The mesh between your servers also asks your router for a UPnP mapping for its own port (UDP 51820), which helps it find a direct path to your other servers.

::: warning
UPnP lets any program on your network open ports on your router. Cloudify only asks for the ports of the endpoints you create and its mesh port. If you prefer to keep UPnP off, use a gateway server or manual forwards.
:::

## Dynamic DNS

Most home internet connections get a new public IP from time to time. Cloudify checks the public IP every five minutes and updates the DNS records of TCP and UDP endpoints that point at it. You do not need a separate dynamic DNS service.

Websites through Cloudflare Tunnel do not depend on your IP at all.

## CGNAT

Some providers, especially mobile and fibre providers, put many customers behind one shared public IPv4 (carrier-grade NAT, CGNAT). You can tell when your router's WAN address is in `100.64.0.0/10`, or differs from the address websites show as your IP. Behind CGNAT nobody can reach your server from outside on IPv4: UPnP and port forwarding on your own router do not help.

What still works:

- **The console and websites** through Cloudflare Tunnel.
- **Joining a cluster.** Your server reaches the other servers through the mesh relay over Cloudflare when no direct path exists.
- **TCP and UDP endpoints through a gateway.** Add a server with a public IP to your cluster, for example a small VPS. Cloudify routes your endpoints through it automatically.
- **IPv6.** If your provider gives you public IPv6, Cloudify listens for TCP and UDP endpoints on it and publishes AAAA records. Many routers block incoming IPv6 by default, so allow the port in the router's IPv6 firewall. Visitors without IPv6 still cannot connect this way.
- **Private access** with `cloudify forward`.

## Monitoring endpoints at home

A server cannot test its own router from inside your network. When your cluster has another server on a different connection, it checks your forwarded TCP endpoints from outside. With a single home server, or when every server shares one address, those endpoints are not monitored from outside today.

## More

- [Domains and endpoints](/features/domains-and-endpoints) for endpoint options.
- [Networking](/features/networking) for the mesh and the relay.
- [Add servers](/guide/add-servers) to combine a home server with a VPS.
