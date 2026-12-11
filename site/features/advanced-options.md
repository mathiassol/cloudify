# Advanced container options

Some apps need more than a normal container gives them: a GPU for video transcoding, a USB stick for home automation, the server's own network to discover devices, or extra Linux capabilities for a VPN. Cloudify offers these as advanced options. They weaken the isolation between the pod and the server, so they are off by default and need their own permission.

::: warning
A pod with these options can affect other pods and the server itself. Use them only for apps whose documentation asks for them, and only for images you trust.
:::

## The options

| Option | Console | CLI | Compose key |
|---|---|---|---|
| Host devices | **Devices** | `--device /dev/dri` | `devices` |
| All NVIDIA GPUs | **NVIDIA GPUs** | `--gpus nvidia` | `gpus`, `deploy.resources.reservations.devices` |
| Add Linux capabilities | **Add capabilities** | `--cap-add NET_ADMIN` | `cap_add` |
| Drop Linux capabilities | **Drop capabilities** | `--cap-drop NET_RAW`, `--cap-drop ALL` | `cap_drop` |
| Kernel settings | **Kernel settings (sysctls)** | `--sysctl net.core.somaxconn=1024` | `sysctls` |
| Resource limits | **Resource limits (ulimits)** | `--ulimit nofile=4096:8192` | `ulimits` |
| Extra `/etc/hosts` entries | **Extra /etc/hosts entries** | `--add-host db.lan:192.168.1.20` | `extra_hosts` |
| The server's network | **Use the server's network** | `--host-network` | `network_mode: host` |
| Privileged | **Privileged** | `--privileged` | `privileged` |
| Read-only root filesystem | **Read-only root filesystem** | `--read-only` | `read_only` |
| Init process | **Init process** | `--init` | `init` |
| No seccomp filter | **No seccomp filter** | `--seccomp-unconfined` | `security_opt: [seccomp=unconfined]` |

The list flags (`--device`, `--cap-add`, `--cap-drop`, `--sysctl`, `--ulimit`, `--add-host`) can be repeated.

### Devices

`/dev/x` passes a host device into the pod at the same path. `/dev/x:/dev/y` puts it at another path, and `/dev/x:/dev/y:rw` limits its permissions (any of `r`, `w`, `m`; the default is `rwm`).

```sh
cloudify pods create jellyfin --image jellyfin/jellyfin -p 8096 -v /config -v /media --device /dev/dri
cloudify pods create ha --image ghcr.io/home-assistant/home-assistant:stable --host-network \
  --device /dev/ttyUSB0:/dev/ttyACM0 -v /config
```

Intel and AMD GPUs are devices: pass `/dev/dri`.

### NVIDIA GPUs

`--gpus nvidia` gives the pod all NVIDIA GPUs of the server. The server needs the NVIDIA container toolkit; without it the pod does not start and says so. Choosing single GPUs is not supported.

::: details Not tested on real hardware yet
GPU pass-through is built on containerd's NVIDIA support, but it has not yet been tested on a server with an NVIDIA GPU. If you try it, expect rough edges.
:::

### Capabilities

Names are Linux capabilities without the `CAP_` prefix, such as `NET_ADMIN`, `SYS_TIME` or `NET_RAW`. `--cap-drop ALL` removes every capability.

### Sysctls

Only kernel settings that apply per container are allowed: `net.*`, `kernel.shm*`, `kernel.msg*`, `kernel.sem` and `fs.mqueue.*`. A pod on the server's network cannot set `net.*`, because that would change the server's own network.

### Ulimits

`NAME=SOFT[:HARD]`, for example `nofile=4096:8192`. With one number, soft and hard are the same. `unlimited` (or `-1`) means no limit. Names are `nofile`, `nproc`, `memlock`, `core`, `cpu`, `data`, `fsize`, `locks`, `msgqueue`, `nice`, `rss`, `rtprio`, `rttime`, `sigpending`, `stack` and `as`.

### The server's network

With **Use the server's network** the pod listens on the server's own addresses, like a program installed on the server. Apps that discover devices on your local network (Home Assistant, some media servers) need this.

Such a pod:

- has no private network, so it cannot be in a [project](/features/compose-and-projects) and has no aliases;
- is reached by other pods at the server's address, not by name;
- restarts in place when its settings change (no temporary copy serves meanwhile), and a compose service with `network_mode: host` runs as one copy.

### Privileged

Every capability and every host device. This is close to running the app directly on the server. Avoid it unless the app's documentation asks for it; often a device or a capability is enough.

### No seccomp filter

Container pods run with the same system call filter (seccomp profile) Docker applies by default. It blocks calls that are rarely needed and often used to attack the kernel. A few apps need it off, for example some browsers in sandboxes and debuggers. Privileged pods never have the filter.

### Read-only root filesystem

Everything except volumes becomes read-only. A good extra layer for apps that write only to their volumes.

### Init process

Runs a small init as process 1 that reaps zombie processes. Useful for images whose main program starts child processes but does not clean them up.

## Where to set them

- **Console**: in the pod form (Deploy → **Custom pod**, or **Settings → Edit pod spec**), open **Advanced container options** at the end. The section appears only for containers.
- **CLI**: the flags above, on `cloudify pods create` or `cloudify pods edit`.
- **Compose**: the compose keys above are mapped automatically. The import plan warns that the service needs advanced options.

```sh
cloudify pods edit wg --cap-add NET_ADMIN --sysctl net.ipv4.ip_forward=1 --device /dev/net/tun
```

## Limits

- **Containers only.** Sandboxes and VMs are refused; their isolation is the point.
- Not supported: `security_opt`, host PID and IPC namespaces, and sharing another pod's network. A compose import says so for each service.

## The permission

Advanced options need the **Advanced container options** permission (`pods.advanced`). It can only be given for everything, not for one pod or project, and no project access level includes it. Give it only to people you would trust with root on your servers.

- Without it, creating a pod with advanced options is refused, and so is a compose file or app that needs them.
- People without it can still edit other settings of a pod that has advanced options. They see the options but cannot change them.

How to give permissions is on [Users and permissions](/features/users-and-permissions).

## Health checks

Health checks are not an advanced option: every pod can have one. See [Health and monitoring](/features/health-and-monitoring).
