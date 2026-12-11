# cloudify keys

Your SSH keys and who can log in to your servers

Also: `ssh-keys`

## cloudify keys add

Add a public key (default: ~/.ssh/id_ed25519.pub; - reads stdin)

```sh
cloudify keys add [public-key-file] [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--name` |  | name for the key (default: its comment) |

## cloudify keys import

Import the public keys on a GitHub profile

```sh
cloudify keys import <github-user>
```

## cloudify keys ls

List your SSH keys

```sh
cloudify keys ls
```

## cloudify keys rm

Remove one of your keys (also from every server)

```sh
cloudify keys rm <id>
```

## cloudify keys servers

Every key on every server, password login and recent logins

```sh
cloudify keys servers
```

