# cloudify quotas

Caps on what a user creates or a project holds (pods, CPU, memory, disk)

## cloudify quotas ls

List quotas and what they use

```sh
cloudify quotas ls
```

## cloudify quotas rm

Remove a quota

```sh
cloudify quotas rm <user:NAME|project:ID>
```

## cloudify quotas set

Set a quota (0 removes a cap; all 0 removes the quota)

```sh
cloudify quotas set <user:NAME|project:ID> [flags]
```

Examples:

```sh
cloudify quotas set user:alice --pods 5 --cpu 4 --memory 8192
cloudify quotas set project:shop --memory 16384 --disk 200
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--cpu` |  | CPU cores (pods then need a CPU limit) |
| `--disk` |  | disk budget in GB (pods with volumes then need a disk budget) |
| `--memory` |  | memory in MB (pods then need a memory limit) |
| `--pods` |  | pods (copies count) |

