# Image updates

Cloudify checks whether a newer version of each pod's image is available, tells you, and can update pods by hand or automatically. Every update takes a snapshot first and rolls back on its own if the pod does not come back healthy.

## What counts as a newer image

A pod's image is a name and a tag, such as `nginx:1.27` or `vaultwarden/server:latest`. When the image behind that same tag changes in the registry, Cloudify reports a newer image. It does not switch tags: a pod on `postgres:16` is never moved to `postgres:17`. To change the tag, edit the pod's image (see [Pods](/features/pods#change-a-pod)).

Not checked:

- VM pods (update the OS inside the VM instead);
- images pinned to a digest (`app@sha256:...`), which never change.

Private images are checked with the saved [registry logins](/features/registries).

## Checks

Each server checks the images of its own pods every 6 hours, a few pods at a time. When a newer image appears, you get a notification ("New image for web").

To check one pod now, click **Check now** in the **Image updates** panel on the pod's **Overview** tab, or:

```sh
cloudify images check web
cloudify images ls                 # every pod's image and state
cloudify images ls --updates       # only pods with a newer image
```

The panel shows the state: **Up to date**, **Newer image available**, **Updating**, **Check failed** or **Not checked yet**.

## Update by hand

Click **Update now** on the pod's **Overview** tab, or:

```sh
cloudify images update web
```

An update:

1. takes a snapshot of the pod's volumes (if it has any), so a rollback also undoes data changes the new version made;
2. keeps the image the pod runs now;
3. pulls the new image;
4. restarts the pod on it;
5. waits up to 5 minutes for the pod to run and pass its [health check](/features/health-and-monitoring), and then for it to keep running for 30 seconds without restarting.

If step 4 or 5 fails, Cloudify puts the previous image back, restores the snapshot, and tells you why. The pod is then where it was before, data included.

::: tip
A health check makes updates much safer. Without one, "running" is the only test, and an app that starts but does not work is not noticed.
:::

## Automatic updates

Choose what happens when a newer image appears, under **When a newer image appears** in the panel, or with `cloudify images policy`:

| Console | CLI | What happens |
|---|---|---|
| **Notify me** | `--notify` | Check and tell you. This is the default |
| **Update automatically** | `--auto` | Check and update, with the same snapshot and rollback |
| **Do not check** | `--off` | No checks for this pod |

```sh
cloudify images policy web --auto
cloudify images policy web --auto --window "0 4 * * *"    # only start updates around 04:00
cloudify images policy web --notify
```

**Only start updates at** (`--window`) takes a cron schedule, with the same syntax as [scheduled tasks](/features/schedules#schedules). An automatic update then starts only within an hour after a scheduled time. Without a window, it starts any time a newer image is found.

If an automatic update was rolled back, Cloudify does not try the same image again. It tries again when the registry has another new version.

## Go back to the previous image

After a successful update, the previous image is kept. To switch back, click **Back to previous image** in the panel, or:

```sh
cloudify images rollback web
```

This changes only the image. The pod's data stays as it is now. If you need the data from before the update too, restore the snapshot taken before the update (see [Backups](/features/backups)).

## Notifications

You are told when:

- a pod has a newer image;
- a pod was updated;
- an update failed and was rolled back.

Set up where notifications go on [Health and monitoring](/features/health-and-monitoring).

## Permissions

Seeing image states and checking needs **View pods**. Updating, going back and changing the policy need **Manage pods** on the pod.
