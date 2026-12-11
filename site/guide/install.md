# Install Cloudify

This page covers what your first server needs, the one-line install, the setup wizard, the Cloudflare token, LAN-only and unattended installs, pinning a version, and what happens when you run the installer again.

## Requirements

| | Minimum | Notes |
|---|---|---|
| Operating system | Ubuntu 22.04 or newer, Debian 12 or newer | Other Debian-based systems install with a warning ("not officially supported"). Anything else is refused. |
| CPU architecture | amd64 (x86_64) or arm64 (aarch64) | 32-bit systems are refused. On a Raspberry Pi, use a 64-bit OS. |
| Init system | systemd | Containers without systemd (for example LXC or Docker images) are not supported. |
| Memory | 1 GB | The installer stops below about 900 MB. Plan for more: your apps need memory too. |
| Free disk | 3 GB in `/var/lib/cloudify` | Images, volumes and snapshots live there, so give it room to grow. |
| Access | root | Run the installer with `sudo` or as root. |
| Network | Outbound internet | The installer downloads packages from your distribution's mirrors, gVisor, `cloudflared` and the Cloudify release from GitHub. |

Optional:

- **Hardware virtualization (KVM)** for VM pods. The installer checks for `/dev/kvm` or the CPU's `vmx`/`svm` flags. Without it, VM pods are disabled and containers and sandboxes still work.
- **A domain on Cloudflare** for HTTPS on your own domain without opening ports. A free Cloudflare plan is enough. The domain's DNS must be managed by Cloudflare.

A few sizing hints:

- 1–2 GB of RAM runs Cloudify itself and a couple of small sites or a small database.
- A Minecraft server with mods wants 6 GB or more. Large apps such as Immich need about 6 GB on their own.
- Use an SSD. Databases and builds are slow on spinning disks and SD cards.

## The one-line install

Log in to the server over SSH and run:

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
```

The installer works in six steps and prints a line for each check:

1. **Checking this server**: root, systemd, OS version, CPU architecture, memory and free disk, and whether hardware virtualization is available.
2. **Installing system packages**: containerd, runc, QEMU, nftables and a few tools, then gVisor (`runsc`) and `cloudflared`. If gVisor cannot be installed, sandboxed pods are disabled and everything else works.
3. **Preparing the host**: starts containerd, loads the KVM and TUN kernel modules and turns on IP forwarding.
4. **Downloading Cloudify**: downloads `cloudifyd` and the `cloudify` CLI, then verifies the release's Ed25519 signature and each file's SHA-256 checksum. A bad signature or checksum stops the install.
5. **Installing Cloudify**: puts the binaries in `/var/lib/cloudify/versions/<version>/`, links them into `/usr/local/bin` and creates the `cloudifyd` systemd service.
6. **Setting up**: starts the setup wizard.

Everything the package manager prints goes to `/var/log/cloudify-install.log`. If a step fails, the installer shows the last lines of that log. See [Troubleshooting](/guide/troubleshooting) for common failures.

::: tip
The installer copes with busy first boots. It waits for automatic updates or cloud-init to release the package lock, repairs a package install that a reboot cut off, and retries flaky mirrors.
:::

## The setup wizard

The wizard first shows what it found on the server: CPU, memory, free disk, and which pod types are available (containers, gVisor sandboxes, KVM virtual machines). Then it asks four things.

### 1. How Cloudify is reachable

- **On my own domain over HTTPS, through Cloudflare (recommended).** The console gets an address such as `https://console.example.dev`. Traffic comes in through a Cloudflare Tunnel, so you open no ports.
- **Only on my local network (no domain, plain HTTP).** The console listens on port 7080 of every network interface, for example `http://192.168.1.20:7080`. You can connect Cloudflare later in the console under **Settings → General**.

### 2. Cloudflare API token

The wizard prints a link that opens Cloudflare's token form with the right permissions filled in. Check that the token has these permissions, add any that are missing, create it and paste it into the wizard:

| Scope | Permission | Access |
|---|---|---|
| Zone | Zone | Read |
| Zone | DNS | Edit |
| Account | Cloudflare Tunnel | Edit |

Under zone resources, choose all zones, or only the domains you want Cloudify to use. Cloudify uses the token to create the tunnel and DNS records. It is stored encrypted on your servers.

The wizard tests the token right away. It tells you if Cloudflare rejected it, if it cannot read your domains (add **Zone → Zone → Read**) or if it cannot manage tunnels (add **Account → Cloudflare Tunnel → Edit**). You can then paste a new token, continue with local network only, or quit.

### 3. Domain and console address

Pick one of your Cloudflare domains and a subdomain for the console. The default is `console`, which gives `https://console.example.dev`. If that name already has a DNS record, the wizard shows it and asks before replacing it. A record that already points at a Cloudflare tunnel is reused.

Pods can later be published on any of your Cloudflare domains, not only this one.

### 4. Owner account

Choose a username and a password of at least 10 characters. The owner can do everything. There is no public sign-up: you create other accounts or one-time invite links in the console.

The wizard shows a summary, asks **Set up Cloudify now?**, then creates the server's keys, stores the token, creates your account, sets up the tunnel and DNS, and starts the service. It waits until the console answers (up to three minutes for a new DNS name) and prints:

- the console address,
- the commands to install the CLI (`curl -fsSL https://console.example.dev/cli.sh | sh`, or `irm https://console.example.dev/cli.ps1 | iex` on Windows),
- where to add servers (**Console → Nodes → Add server**),
- how to follow the logs (`journalctl -u cloudifyd -f`).

### First sign-in

Open the console and sign in as the owner. You set up two-factor authentication first (an authenticator app or a passkey). It is required for the owner. Passkeys need HTTPS, so on a LAN-only install use an authenticator app.

Then [deploy your first app](/guide/first-app).

## LAN-only and unattended installs

To install without the wizard, for example from a script or cloud-init, set `CLOUDIFY_NO_SETUP=1`. The installer then stops after installing:

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo CLOUDIFY_NO_SETUP=1 bash
```

Then run the setup with flags instead of questions. With Cloudflare:

```sh
sudo cloudifyd setup --owner admin:'a long password' --cf-token "$TOKEN" --domain example.dev --subdomain console
```

Without Cloudflare, reachable on your local network:

```sh
sudo cloudifyd setup --owner admin:'a long password' --listen 0.0.0.0:7080
```

Flags of `cloudifyd setup`:

| Flag | Meaning |
|---|---|
| `--owner user:password` | Create the owner account and skip the wizard. |
| `--cf-token` | Cloudflare API token. Needs `--domain`. |
| `--domain` | The Cloudflare domain for the console, for example `example.dev`. |
| `--subdomain` | Console subdomain. Default `console`. |
| `--listen` | HTTP listen address. Default `127.0.0.1:7080`. Use `0.0.0.0:7080` for LAN access without Cloudflare. |
| `--token-file` | Write an owner access token (valid 24 hours) to this file, for automation. |
| `--no-start` | Do not enable and start the systemd service. |
| `--restore` | Rebuild a lost cluster from a recovery file instead. See [Recovery](/features/recovery). |

If the installer finds no terminal (for example when run by cloud-init), it installs and prints `sudo cloudifyd setup` as the next step.

## Pin a version

The `latest` address always installs the newest release. To install a specific version, use that release's installer:

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/download/v0.1.27/install.sh | sudo bash
```

Every release's installer is stamped with its own version, so it installs exactly that release. You can also set `CLOUDIFY_VERSION=0.1.27` in the environment of the installer.

## Running the installer again

On a server that is already set up (it has `/etc/cloudify/cloudifyd.json`), the installer stops after its checks and prints the installed version and how to update: in the console under **Settings → Updates**, or with `cloudify system update`. See [Updates](/guide/updates).

To reinstall the binaries anyway, for example after deleting them by accident, set `CLOUDIFY_FORCE=1`. Your data and configuration are kept:

```sh
curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo CLOUDIFY_FORCE=1 bash
```

If the setup wizard was cancelled or failed, run it again with `sudo cloudifyd setup`. It is safe to re-run: state left by an unfinished setup is moved aside to `/var/lib/cloudify.incomplete-<time>`. Once setup has finished, `cloudifyd setup` refuses to run again.

## Where things are

| Path | What |
|---|---|
| `/etc/cloudify/cloudifyd.json` | This server's configuration |
| `/var/lib/cloudify` | State, pod data, snapshots and installed versions |
| `/usr/local/bin/cloudifyd`, `/usr/local/bin/cloudify` | The daemon and the CLI (links into `/var/lib/cloudify/versions`) |
| `/var/log/cloudify-install.log` | Installer log |

The full list, with ports, is in [Ports and paths](/reference/ports-and-paths).
