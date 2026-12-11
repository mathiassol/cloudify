# OVHcloud

This page covers running Cloudify on OVHcloud VPS, Public Cloud instances and dedicated servers: installing the OS, where to paste the setup script, the Edge Network Firewall and VM pods. Read [Choosing a provider](/providers/) first for the general requirements.

## Which product

- **VPS**: a virtual server with a fixed monthly plan. Good for a first server or a gateway with a public IP.
- **Public Cloud instances**: virtual servers created from the Public Cloud section, with cloud-init support. The easiest way to add servers automatically.
- **Dedicated servers** (Bare Metal): physical machines. The only OVHcloud option where you can count on hardware virtualization for VM pods.

Pick at least 2 GB of RAM for comfort; Cloudify itself needs 1 GB.

## VPS

### Install the operating system

A new VPS comes with the OS you chose when ordering. To change it, open the VPS in the OVHcloud Console, click **Reinstall my VPS** under the current operating system, and choose Ubuntu 22.04 or newer, or Debian 12 or newer. You can add your SSH key in the same panel. Reinstalling erases the VPS's disks.

OVHcloud attaches the VPS's public IPv6 address during installation. The console's VPS page shows it under **IPv6/Gateway**.

### Install Cloudify

OVHcloud does not document a field for a custom script when installing or reinstalling a VPS. Log in over SSH as root, then:

- for your first server, run the [one-line install](/guide/install):

  ```sh
  curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
  ```

- to add the VPS to an existing cluster, paste a provider setup script (**Nodes → Add server → Provider setup script** in your Cloudify console) into the shell, or run the one-time join command.

## Public Cloud instances

Public Cloud instances run cloud-init, so a setup script can install Cloudify and join your cluster on first boot.

1. In your Cloudify console, open **Nodes → Add server → Provider setup script** and copy the script, or run `cloudify nodes add --script --name ovh > setup.sh`.
2. In the OVHcloud Console, create a Public Cloud instance with Ubuntu or Debian and your SSH key.
3. In the creation wizard, open **Advanced settings (optional)** and paste the script into **Post-installation script**.
4. Create the instance. It shows up on your **Nodes** page a few minutes after it boots.

With the OpenStack CLI, pass the script as user data:

```sh
openstack server create --key-name <key> --image <image> --flavor <flavor> --user-data ./setup.sh cloudify-3
```

OVHcloud notes that a script at creation can make the instance take longer to be ready. Follow progress on the instance with `tail -f /var/log/cloudify-setup.log`.

## Dedicated servers

Install Ubuntu or Debian from the OVHcloud Console. When you install through the OVHcloud API, the OS installation accepts a post-installation script, so you can pass the setup script there. Otherwise log in after installation and run the one-line install, the join command, or paste the setup script into a root shell.

Dedicated servers have hardware virtualization, so VM pods work. Check that it is enabled if the installer reports `no hardware virtualization`.

## Edge Network Firewall

OVHcloud's Edge Network Firewall filters traffic to a public IP before it reaches your server. It is available for dedicated servers, VPS and Public Cloud instances. Things to know:

- It is set up per IP address: open the **IP addresses** page in the OVHcloud Console and click the status in the **Edge Firewall** column of the IPv4.
- It works for **IPv4 only**. IPv6 traffic is not filtered by it.
- It is **stateless**. Replies to your server's own connections are not let through automatically. OVHcloud recommends a first rule that permits **TCP** with the **ESTABLISHED** option, and a rule for UDP replies from DNS servers (source port 53).
- Once an IP has a rule, you can turn the firewall on or off with a switch. When OVHcloud's anti-DDoS system detects an attack, the firewall is turned on automatically with your rules, even if you had it off.
- Fragmented UDP packets are dropped by default.

If you turn it on, add rules for:

| Protocol | Port | Why |
|---|---|---|
| TCP | ESTABLISHED | Replies to your server's own connections (downloads, Cloudflare Tunnel) |
| UDP | source port 53 | DNS replies |
| TCP | 22 | Your SSH access |
| UDP | 51820 | Mesh links to your other servers, and STUN replies |
| TCP / UDP | each endpoint port you publish | Game servers and other TCP/UDP endpoints |
| TCP | 80 and 443 | Only if you use HTTPS without Cloudflare on this server |

Websites through Cloudflare Tunnel need only the established-connections rule.

::: warning
Rules apply during an attack even when you turned the firewall off. If you stop using the firewall, delete its rules too, or they may block Cloudify the next time an attack is mitigated.
:::

## VM pods on VPS and Public Cloud

OVHcloud does not document nested virtualization for VPS or Public Cloud instances. If the installer prints `no hardware virtualization: VM pods disabled`, VM pods are not available there; containers and gVisor sandboxes work. Run VM pods on a dedicated server or another machine with hardware virtualization.

## Endpoints

When the server has its public IPv4 on its own network interface, Cloudify publishes TCP and UDP endpoints directly on it, and `cloudify endpoints ls` shows them as `active (direct)`. If an endpoint shows **Needs port forward** instead, see [Troubleshooting](/guide/troubleshooting#an-endpoint-does-not-work).
