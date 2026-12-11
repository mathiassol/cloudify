# Secrets and variables

Pods get their configuration from environment variables, shared project variables and secrets. Variables are plain text and anyone who can see the pod can read them. Secrets are encrypted, and only people with the right permission can read their values. This page explains both, the scopes a secret can have, and how pods receive them.

## Variables

### A pod's own variables

Set them in the **Environment** section of the pod's form, or with `-e`:

```sh
cloudify pods create api --image ghcr.io/me/api:1 -e NODE_ENV=production -e LOG_LEVEL=info
cloudify pods edit api -e LOG_LEVEL=debug
cloudify pods edit api -e LOG_LEVEL=          # an empty value removes it
```

Changing a variable restarts the pod.

### Shared project variables

Every pod of a [project](/features/compose-and-projects) gets the project's shared variables, for all environments or one:

```sh
cloudify projects set shop DATABASE_URL=postgres://db/shop
cloudify projects set shop LOG_LEVEL=debug --env staging
```

When the same name is set in more than one place, the most specific wins:

1. the pod's own variable;
2. the project variable for the pod's environment;
3. the project variable for all environments.

### Compose variables

`${VARIABLES}` in a compose file are filled from the `.env` file, from `--var` on the command line, or from the values you enter in the console. They are stored sealed with the stack. See [Compose and projects](/features/compose-and-projects#with-the-cli).

::: warning
Variables are not secret. Anyone with **View pods** on a pod sees its variables, and anyone who can see a project sees its shared variables. Put passwords, tokens and keys in secrets.
:::

## Secrets

A secret is a named value, encrypted with the cluster key. Pods ask for secrets by name in their settings, and receive the value when they start.

### Scopes

A secret belongs to a scope. When a pod asks for a name, Cloudify looks for it in this order and takes the first one it finds:

| Order | Scope | Console | Where it is stored |
|---|---|---|---|
| 1 | Pod | **Pod** | On the pod's server |
| 2 | Project environment (`shop/staging`) | **Project** | Every server |
| 3 | Project (`shop`) | **Project** | Every server |
| 4 | Machine (one server) | **Server** | On that server |
| 5 | Global | **Global** | Every server |

So you can set a global `SMTP_PASSWORD` for every pod and override it for one project, one environment or one pod. A pod that asks for a secret that exists in none of the scopes does not start, and its status says which secret is missing.

A machine secret is used only by pods running on that server. It suits things that really differ per server.

::: warning Machine and global secrets need reveal permission
A pod can read every secret it uses, so whoever sets up the pod can read them too. Only people who may reveal every secret (`secrets.reveal` on everything) can give a pod a machine or global secret. When someone else adds a secret name to a pod, Cloudify looks for it in the pod and its project only, and the pod does not start if it is not there.
:::

### Create a secret

In the console, open **Secrets** (or a pod's **Secrets** tab) and add one. Choose the **Scope**, then the pod, project or server it belongs to. Names use letters, digits, `_`, `.` and `-`, and start with a letter or `_`. Values can be up to 1 MiB, and **Multi-line** values (keys, certificates) are fine.

```sh
cloudify secrets set DB_PASSWORD --scope pod --target api --value 's3cret'
cloudify secrets set STRIPE_KEY --scope project --target shop/production
cloudify secrets set SMTP_PASSWORD                  # global; asks for the value
cat key.pem | cloudify secrets set TLS_KEY --scope global
```

| Flag | Meaning |
|---|---|
| `--scope` | `global` (default), `machine`, `project` or `pod` |
| `--target` | The pod name (pod), the server's node id (machine), or `project` or `project/environment` (project) |
| `--value` | The value. Leave it out to type it at a hidden prompt or pipe it in, so it does not end up in your shell history |
| `--description` | A note about what it is for |

Setting an existing secret again replaces its value and raises its version.

```sh
cloudify secrets ls
cloudify secrets ls --scope project --target shop
cloudify secrets reveal pod:api:DB_PASSWORD
cloudify secrets rm pod:api:DB_PASSWORD
```

A secret's id is `scope:target:name`, for example `global::SMTP_PASSWORD` or `project:shop/production:STRIPE_KEY`. `cloudify secrets ls` shows the ids.

### Give a secret to a pod

In the pod's form, open **Advanced** and add rows under **Secrets**: the **Secret name**, the **Environment variable** to put it in, and/or a **File name**.

```sh
cloudify pods create api --image ghcr.io/me/api:1 --secret DB_PASSWORD
cloudify pods create api --image ghcr.io/me/api:1 --secret STRIPE_KEY:STRIPE_API_KEY
```

`--secret NAME` puts the secret in the variable `NAME`. `--secret NAME:VAR` uses another variable name. To deliver a secret as a file, use the console or a [spec file](/features/pods#a-spec-file):

```yaml
secrets:
  - name: TLS_KEY
    file: tls.key
  - name: DB_PASSWORD
    env: DB_PASSWORD
```

The pod's **Secrets** tab shows **Used by this pod**: which secrets it asks for and how they arrive.

### How pods receive secrets

- **As an environment variable**, like any other variable. A secret wins over a plain variable of the same name.
- **As a file** in `/run/cloudify/secrets/<file name>`, read-only (mode `0400`). This works in containers and sandboxes.
- **In a VM**, secrets given as variables are written, with the plain variables, to `/etc/cloudify/env` inside the VM. Secret files are not delivered to VMs. See [VMs and sandboxes](/features/vms-and-sandboxes#environment-variables-and-secrets).

Pods read secrets when they start. After you change a secret's value, restart the pods that use it.

Apps from a compose file get their `secrets:` as files under `/run/secrets` instead, because those come with the compose file. See [Compose and projects](/features/compose-and-projects#what-carries-over).

## Who can see what

| Permission | Allows |
|---|---|
| View secrets (`secrets.view`) | List secret names. Never values |
| Write secrets (`secrets.write`) | Create, change and delete secrets |
| Reveal secrets (`secrets.reveal`) | Read values in plain text |

Each is checked against the secret's scope:

- a pod secret against the pod (`pod:api`);
- a project secret against the project or the environment (`project:shop`, `project:shop/production`);
- global and machine secrets need the permission on everything.

So a person who holds developer access to project `shop` can create and change its secrets, and sees only their names; someone with admin access to the project can also reveal them. People without access to a project do not see its secrets at all. See [Users and permissions](/features/users-and-permissions).

In the console, a revealed value hides itself again after a few seconds.

## Good to know

- Deleting a pod deletes its pod-scoped secrets.
- Deleting a project does not delete its project secrets yet. Remove them by hand.
- Generated passwords from the app catalog and compose imports are stored sealed with the stack, not as secrets.
