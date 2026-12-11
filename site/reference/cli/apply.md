# cloudify apply

Make a project match a project file (config as code)

```sh
cloudify apply -f <project.cloudify.yaml> [flags]
```

```text
Creates or changes a project, its environments, shared variables, pods and
endpoints to match a YAML or JSON file (get one with: cloudify projects export <project>).
Secret values never go in the file: it lists the names pods need. Leaving out variables
keeps the project's shared variables as they are; variables: {} removes them.

The plan is shown first. --prune also deletes the project's pods and endpoints the
file leaves out (with their volumes).
```

Examples:

```sh
cloudify projects export shop -o shop.cloudify.yaml
cloudify apply -f shop.cloudify.yaml --dry-run
cloudify apply -f shop.cloudify.yaml --prune
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--dry-run` |  | only show what would change |
| `-f`, `--file` |  | project file (YAML or JSON; - for stdin) |
| `--prune` |  | delete the project's pods and endpoints the file leaves out |

