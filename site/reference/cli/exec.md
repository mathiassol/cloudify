# cloudify exec

Run a command in a pod and print its output (non-interactive)

```sh
cloudify exec <pod> [--] <command> [args...] [flags]
```

Examples:

```sh
cloudify exec mc -- rcon-cli list
cloudify exec web --sh 'ls -la /usr/share/nginx/html && df -h'
echo 'hello' | cloudify exec box --stdin -- tee /root/hello.txt
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `-e`, `--env` |  | extra environment KEY=VALUE |
| `--sh` |  | run a shell snippet via /bin/sh -c |
| `--stdin` |  | send local stdin to the command |
| `--timeout` | `120` | timeout in seconds (max 1800) |
| `-w`, `--workdir` |  | working directory |

