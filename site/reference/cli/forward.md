# cloudify forward

Reach a pod port from this computer (private, no public endpoint needed)

```sh
cloudify forward <pod> [LOCAL:]PORT [flags]
```

```text
Opens PORT of a pod on this computer through your Cloudify login. Nothing is
published on the internet and no router or firewall changes are needed.
```

Examples:

```sh
cloudify forward minecraft 25565          # then connect Minecraft to localhost
cloudify forward db 15432:5432            # localhost:15432 → pod port 5432
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--address` | `127.0.0.1` | local address to listen on (0.0.0.0 shares it with your network) |

