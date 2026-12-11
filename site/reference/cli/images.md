# cloudify images

Image updates: see which pods have a newer image, update them, set automatic updates

Also: `image`

## cloudify images check

Ask the registry now whether a newer image exists

```sh
cloudify images check <pod>
```

## cloudify images ls

Show each pod's image and whether a newer one is available

```sh
cloudify images ls [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--updates` |  | only pods with a newer image |

## cloudify images policy

Choose what happens when a newer image appears: notify (default), auto or off

```sh
cloudify images policy <pod> [flags]
```

Examples:

```sh
cloudify images policy web --auto --window "0 4 * * *"   # update automatically, at 04:00
cloudify images policy db --notify                          # only tell me
cloudify images policy legacy --off                         # do not check
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--auto` |  | update automatically (snapshot first, roll back on failure) |
| `--notify` |  | only notify about new images |
| `--off` |  | do not check this pod's image |
| `--window` |  | when automatic updates may start (cron), e.g. "0 4 * * *"; default any time |

## cloudify images rollback

Switch a pod back to the image it ran before its last update (data unchanged)

```sh
cloudify images rollback <pod>
```

## cloudify images update

Update a pod to its newest image (snapshot first, roll back if it does not come up)

```sh
cloudify images update <pod> [flags]
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--wait` | `15m0s` | how long to wait for the result |

