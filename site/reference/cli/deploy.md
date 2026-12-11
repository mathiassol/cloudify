# cloudify deploy

Deploy an app from the catalog

```sh
cloudify deploy <template> [flags]
```

Examples:

```sh
cloudify deploy minecraft-java --name mc --set type=NEOFORGE --set version=1.21.1 \
--set modrinth=create,jei,sodium --set memory=6G --endpoint mc.example.dev:tcp:25565 --wait
cloudify deploy static-site --name site --endpoint www.example.dev
cloudify deploy node-app --name api --set repo=https://github.com/me/api --endpoint api.example.dev
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--dry-run` |  | show the rendered pod spec without deploying |
| `--endpoint` |  | publish host[:kind[:port[:publicPort]]], e.g. mc.example.dev:tcp:25565 (repeatable) |
| `--name` |  | pod name (default: template id) |
| `--node` |  | node to run on (default: auto) |
| `--set` |  | template parameter key=value (repeatable; lists are comma-separated) |
| `--wait` |  | wait until the pod is running |

