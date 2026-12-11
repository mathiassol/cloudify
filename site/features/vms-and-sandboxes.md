# VMs and sandboxes

Every pod runs with one of three kinds of isolation: a container, a gVisor sandbox or a KVM virtual machine. This page explains the difference, when to pick which, what each one needs on the server, and what does not work in sandboxes and VMs.

## The three kinds

| | Container | Sandbox | Virtual machine |
|---|---|---|---|
| Technology | runc | gVisor (runsc) | QEMU with KVM |
| Kernel | Shares the server's kernel | A kernel written in user space, between the app and the server | Its own Linux kernel |
| Starts from | Any OCI image | Any OCI image | An OS image (Ubuntu or Debian) |
| Speed and memory | Fastest, lightest | A little slower | Needs the most memory |
| Isolation | Good for apps you trust | Much harder to escape | Strongest |
| CLI value | `container` (default) | `sandbox` | `vm` |

You choose the isolation when you create a pod, in the **Isolation** section of the Deploy form or with `--isolation`. It cannot be changed later: to switch, create a new pod and copy the data over.

```sh
cloudify pods create web --image nginx:alpine -p 80                       # container
cloudify pods create runner --isolation sandbox --image node:22 -p 3000   # sandbox
cloudify pods create dev --isolation vm --image ubuntu-24.04 --memory 4096 # VM
```

## Which one to pick

- **Container** for almost everything: web apps, databases, game servers, anything from the [app catalog](/features/catalog). It is what Docker uses, and it is the only kind that supports [advanced options](/features/advanced-options), a game server console and the install step of imported game servers.
- **Sandbox** for code you do not fully trust: builds of other people's projects, user-submitted scripts, a public demo. The app sees gVisor's kernel instead of the server's, so a bug in the app is much less likely to reach the server.
- **Virtual machine** when you need a whole machine: your own kernel or kernel modules, Docker or systemd inside, a desktop-like dev box, or the strongest separation from the rest of the server.

## What each kind needs

The installer sets up all three where the server allows it. Servers that cannot run a kind simply do not offer it, and Cloudify places those pods on servers that can.

- **Containers** need containerd and runc. The installer installs them; they work on every supported server.
- **Sandboxes** need gVisor. The installer adds gVisor's package repository and installs `runsc`. If that fails, it says "gVisor unavailable: sandboxed pods disabled (containers and VMs still work)".
- **VMs** need hardware virtualization (`/dev/kvm`) and QEMU. The installer installs QEMU and reports "hardware virtualization available (VM pods)" or "no hardware virtualization: VM pods disabled, containers work".

Most home servers and dedicated servers have hardware virtualization (enable VT-x or AMD-V in the BIOS if it is off). Many cloud VPS plans do not offer nested virtualization, so VM pods are not available there. Check your provider's page under [Providers](/providers/).

In the Deploy form, a kind that no server supports shows **No server supports this yet**, and the server list marks servers without support.

## Virtual machines

### OS images

| Image | Notes |
|---|---|
| `ubuntu-24.04` | The default |
| `ubuntu-22.04` | |
| `debian-12` | |
| `debian-13` | |

Each is the official cloud image for the server's architecture (amd64 or arm64). A server downloads an image once, the first time a VM needs it.

### Size

| Setting | Default | Limits |
|---|---|---|
| CPU cores (`--cpu`) | 2 | Rounded up to whole cores |
| Memory (`--memory`, MB) | 2048 | |
| Disk (`--disk`, GB) | 20 | 4 to 4096 |

You can make the disk bigger later with `cloudify pods edit dev --disk 60` or in the pod's settings; the VM restarts and its root filesystem grows on boot. A disk never shrinks. Changing CPU or memory also restarts the VM and keeps the disk.

### Getting in

Use the **Terminal** tab, `cloudify shell dev`, or `cloudify ssh dev`. You are root. Cloudify reaches the VM over SSH with its own key; password login is off inside the VM. Right after the first start, cloud-init is still setting the VM up, so the terminal may say the VM is still booting. Wait a minute and try again.

The **Files** tab works over SFTP while the VM runs. See [Files, terminal and SSH](/features/files-terminal-ssh).

### Environment variables and secrets

A VM does not run a single program, so there is no process to hand variables to. Instead, Cloudify writes the pod's environment variables and secrets to `/etc/cloudify/env` inside the VM (readable by root only), one `KEY='value'` per line. Use the file from your own services, for example in a systemd unit:

```ini
[Service]
EnvironmentFile=/etc/cloudify/env
```

Secrets delivered as files (`/run/cloudify/secrets`) work only in containers and sandboxes.

### Data

A VM keeps everything on its own disk; volumes are not used. Snapshots and [backups](/features/backups) copy the whole disk. Deleting the pod deletes the disk.

### Network

A VM gets an address on the server's pod network like any other pod. Declare the ports your services listen on, then publish them as [endpoints](/features/domains-and-endpoints) or reach them with `cloudify forward`. A VM in a project also gets the project's name service, so it can reach other pods by name. VMs without a project use public DNS servers.

### What VMs do not support

- Only one copy (`--replicas` is refused for VMs).
- [Advanced container options](/features/advanced-options), a game server console and the install step of imported game servers.
- [Image updates](/features/image-updates): update the OS inside the VM with `apt` instead.
- Continuous replication to another server: VM pods use snapshots instead (continuous copies would need dirty-block tracking of the disk; this is on the roadmap).

## Sandboxes

A sandbox runs a normal OCI image, so most images work unchanged. Differences from a container:

- The **Files** tab shows only the pod's volumes, even while it runs (gVisor keeps the rest of the filesystem inside its own kernel). Use the terminal or `cloudify exec` for files outside volumes.
- [Advanced container options](/features/advanced-options) are for containers only.
- A game server console needs a container.
- Apps that use unusual system calls may not work in gVisor. If an app fails in a sandbox but runs in a container, that is the likely reason.

Terminal, logs, health checks, endpoints, snapshots, backups, copies and image updates work the same as for containers.
