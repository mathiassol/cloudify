# Files, terminal and SSH

Every pod has a file manager, a web terminal and an SSH entrance, and you can reach any pod port from your own computer. This page covers those, and the separate question of SSH access to your servers themselves.

None of this needs open ports or SSH keys for pods: the console and the CLI sign you in with your Cloudify account and check your permissions.

## Files

### In the console

Open the pod and choose the **Files** tab. You can:

- browse folders, or type a path in the path bar;
- **Upload files** or **Upload a folder**, or drop files on the list;
- create a **New folder**, **Rename**, **Delete** and **Download** files;
- select several entries and delete them together;
- **Open as text** to edit a file in the browser, with highlighting for JSON, YAML, TOML, properties, shell, Python, JavaScript and more. Save with Ctrl+S.

A single upload can be up to 8 GB. Uploaded files take the owner of the folder they land in, so an app that runs as a normal user (for example a Minecraft server) can still use them.

What you see depends on the pod:

| Pod | What the file manager shows |
|---|---|
| Running container | The whole filesystem |
| Stopped container, or any sandbox | Only the pod's volumes |
| Running VM | The whole filesystem, over SFTP |

A stopped pod without volumes has no files to show. Remember that in a container only volumes survive a restart (see [Pods](/features/pods#volumes)).

### With the CLI

`cloudify cp` copies files and folders in either direction. A pod path is written `pod:/path`:

```sh
cloudify cp ./mods/create.jar mc:/data/mods/
cloudify cp ./site web:/usr/share/nginx/html
cloudify cp mc:/data/world ./backup/world
```

`cloudify files` does single file operations:

```sh
cloudify files ls mc:/data
cloudify files cat mc:/data/server.properties
echo "motd=Hello" | cloudify files write mc:/data/motd.txt
cloudify files mkdir mc:/data/plugins
cloudify files mv mc:/data/old.txt /data/new.txt
cloudify files rm mc:/data/logs
```

`files rm` deletes folders with everything in them. To download a whole folder, use `cloudify cp` or SFTP (below).

## Terminal

The **Terminal** tab opens a shell in the pod, in the browser. On a phone, a row of special keys (Ctrl+C and arrows) sits under the terminal.

From your computer:

```sh
cloudify shell web                 # interactive shell (also: cloudify sh web)
cloudify shell web -c "top"        # run one program interactively
```

For a VM, the terminal logs in as root over the VM's own SSH server.

## Run a command

`cloudify exec` runs a command and prints its output, without an interactive terminal. It is the tool for scripts and AI agents.

```sh
cloudify exec mc -- rcon-cli list
cloudify exec web --sh 'ls -la /usr/share/nginx/html && df -h'
echo 'hello' | cloudify exec box --stdin -- tee /root/hello.txt
```

| Flag | Meaning |
|---|---|
| `--sh '...'` | Run a shell snippet with `/bin/sh -c` |
| `-w`, `--workdir` | Working directory |
| `-e KEY=VALUE` | Extra environment variable (repeatable) |
| `--stdin` | Send your local input to the command |
| `--timeout` | Seconds before the command is stopped (default 120, at most 1800) |

To type into a game server's own console instead of a shell, use `cloudify console` (see [Game servers](/features/game-servers)).

## SSH into a pod

```sh
cloudify ssh mc
cloudify ssh web -- -L 8080:localhost:80     # with ssh options after --
```

`cloudify ssh` uses the `ssh` program on your computer, connected through Cloudify, so no port is opened on the server. You log in as root. If `ssh` is not installed, it falls back to the built-in terminal.

### scp, sftp, rsync and VS Code

`cloudify ssh-config` prints an entry for each pod you can see, named `cfy-<pod>`:

```sh
cloudify ssh-config >> ~/.ssh/config
scp file.txt cfy-mc:/data/
sftp cfy-mc
rsync -av ./site/ cfy-web:/usr/share/nginx/html/
```

After that, `cfy-mc` works like any SSH host, including in VS Code's Remote-SSH and other editors that connect over SSH. Run `cloudify ssh-config` again after you create new pods, or name the pods you want: `cloudify ssh-config mc web`.

::: tip Host key
The pods' SSH host key is the same on every server. The **SSH** page, tab **Pod SSH**, shows its fingerprint. If `ssh` ever asks you to confirm a host key, compare it with that one.
:::

With `ssh -L`, a target of `localhost` means the pod itself. The app must listen on all addresses (`0.0.0.0`), not only on its own loopback.

## Reach a pod port from your computer

`cloudify forward` opens a pod port on your computer, through your Cloudify login. Nothing is published on the internet, and no router or firewall changes are needed.

```sh
cloudify forward mc 25565          # then connect Minecraft to localhost
cloudify forward db 15432:5432     # localhost:15432 -> pod port 5432
```

The command keeps running while you use the port. It forwards TCP. By default it listens on `127.0.0.1` only; `--address 0.0.0.0` shares it with your local network.

This is a good way to reach a database or an admin page that should never be public. For a public address, add an [endpoint](/features/domains-and-endpoints) instead.

## Who can do what

| Action | Permission |
|---|---|
| Browse and download files | Read files (`pods.files.read`) |
| Upload, edit, rename and delete files | Write files (`pods.files.write`) |
| Terminal, `exec`, `ssh`, SFTP, `forward` | Terminal & exec (`pods.terminal`) |

The **SSH** page, tab **Pod SSH**, lists live SSH and web terminal sessions into pods.

## SSH access to your servers

This part is about logging in to the servers themselves, not to pods.

Open **SSH** in the sidebar. It has three tabs:

- **Your keys**: the public SSH keys of the computers you log in from. **Add SSH key** pastes a `.pub` file; **Import from GitHub** adds the keys on your GitHub profile.
- **Server access**: every key on every server, who it belongs to, recent SSH logins from the servers' own logs, and failed login counts for the last 24 hours. Needs the **Manage nodes** permission (`nodes.manage`).
- **Pod SSH**: how to connect to pods, the host key fingerprint, and live sessions.

```sh
cloudify keys add                      # ~/.ssh/id_ed25519.pub (or id_ecdsa, id_rsa)
cloudify keys add ~/.ssh/work.pub --name work-laptop
cloudify keys import octocat           # keys on github.com/octocat
cloudify keys ls
cloudify keys rm <id>
cloudify keys servers                  # every key on every server, password login, recent logins
```

### How keys reach the servers

People with the **Server login (SSH)** permission (`nodes.ssh`) get their keys installed for `root` on every server, including servers added later. Cloudify keeps its keys in a marked block of root's `authorized_keys` and leaves other lines alone. When someone loses the permission or removes a key, the key is removed from every server.

Then log in as usual:

```sh
ssh root@<server-address>
```

Without that permission, your keys stay in your account only. You do not need keys for pods.

### Keys Cloudify did not add

Each server checks its `authorized_keys` files every two minutes. A key that appears outside Cloudify and belongs to no user raises a "New SSH key" alert. On **Server access** you can:

- **Remove from servers**: delete the key line on the servers where it was found;
- **Assign key to a user**: make it one of that person's keys. While they have Server login, it stays on every server; when they lose it, it is removed everywhere.

SSH logins to a server also raise an alert: informational for a Cloudify user's key, a warning for a password or an unknown key. Set up where alerts go on [Health and monitoring](/features/health-and-monitoring).

### Turn off password login

On **Server access**, switch on **Turn off password login on all servers**. Cloudify adds a small `sshd` setting on every server (also on servers added later) so only keys can log in, and removes it when you switch it off. It checks that every server has a key first, so you cannot lock yourself out.
