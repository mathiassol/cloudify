# cloudify console

Type commands into a game server's console

```sh
cloudify console <pod> [command...]
```

```text
Sends one command to a pod's console, or, without a command, shows the console
output live and sends every line you type (Ctrl-D to leave).

The pod needs a console (cloudify pods edit <pod> --console) and you need the
pods.console permission.
```

Examples:

```sh
cloudify console mc say Hello everyone
cloudify console mc
```

