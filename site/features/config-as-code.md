# Config as code

You can describe a [project](/features/compose-and-projects) in a file and let Cloudify make the project match it. This page covers project files, applying them by hand, applying them from Git on every push (GitOps), and the Terraform provider.

## Project files

A project file is YAML (or JSON) that holds a project's environments, shared variables, pods and endpoints, plus the names of the secrets its pods need. Secret values never go in the file.

```yaml
project: shop
description: The shop
environments: [production, staging]
variables:
  "*": {LOG_LEVEL: info}
pods:
  - name: web
    image: traefik/whoami:v1.10.3
    ports: [{port: 80}]
  - name: web-staging
    environment: staging
    image: traefik/whoami:v1.10.3
    secrets: [{name: STRIPE_KEY, env: STRIPE_KEY}]
endpoints:
  - host: shop.example.dev
    pod: web
    port: 80
```

- `variables` holds shared variables per environment; `"*"` means every environment.
- `pods` use the same fields as a pod spec. A pod without `environment` goes to the first environment in the list.
- `endpoints` can also set `kind`, `publicPort`, `srv`, `path`, `stripPath`, `redirect`, `httpsOnly`, `headers`, `allowIps` and `accessEmails`, like the [endpoint options](/features/domains-and-endpoints).
- `secrets` lists secret names the pods need. Apply warns about missing ones.

Unknown fields are refused, so a typo does not silently do nothing.

### Get a file from an existing project

The easiest start is to export a project you already set up in the console.

In the console: open the project, then use **Download project file** in its menu.

```sh
cloudify projects export shop -o shop.cloudify.yaml
```

Without `-o`, the file goes to standard output. With `--json`, you get JSON instead of YAML.

## Apply a file

Applying makes the project match the file: it creates the project if needed, and creates or changes its environments, variables, pods and endpoints. You always see the plan first.

```sh
cloudify apply -f shop.cloudify.yaml --dry-run     # only show what would change
cloudify apply -f shop.cloudify.yaml               # show the plan, then apply it
cat shop.cloudify.yaml | cloudify apply -f -       # read the file from stdin
```

The plan marks each change with `+` (create), `~` (update) or `-` (delete). Applying a file that matches the project changes nothing.

In the console: **Projects → Apply a project file**. Paste the file, check the changes it lists, then apply.

### What apply leaves alone

- **Pods and endpoints the file does not mention** stay, unless you use `--prune`.
- **Shared variables**: leaving `variables` out keeps the project's variables as they are. `variables: {}` removes them.
- **Secret values**: set them with `cloudify secrets set` or the console (see [secrets and variables](/features/secrets-and-variables)).

### Prune

`--prune` also deletes the project's pods and endpoints that the file leaves out, **with their volumes**. The CLI asks before deleting anything; `--yes` skips the question.

```sh
cloudify apply -f shop.cloudify.yaml --prune
```

In the console, the same switch is **Delete what the file leaves out**.

::: warning
Pruning deletes pod data. Run with `--dry-run` first and read every line that starts with `-`.
:::

### Permissions

Each change is checked against your own permissions. To apply a file you need the permissions for what it changes, such as `pods.create` and `pods.manage` on the project, and `endpoints.manage` for its endpoints. See [users and permissions](/features/users-and-permissions).

## GitOps: apply from Git on every push

Put the project file in a Git repository and connect the repository with `--kind config`. Cloudify applies the file instead of building anything.

```sh
cloudify repos add shop-config https://github.com/me/infra \
  --kind config --path shop.cloudify.yaml --auto-deploy
```

- `--path` is the file in the repository. The default is `cloudify.yaml`.
- `--auto-deploy` applies on every push to the branch. It prints a webhook to add to the repository. See [Git deploys](/features/git-deploys) for webhooks, private repositories (`--auth token` or `--auth ssh`) and `--branch`.
- `--prune` also deletes what the file leaves out.

Each apply runs with the permissions of the person who connected the repository, as they are at that moment. If that person loses a permission, later applies that need it fail. If their account is deleted, connect the repository again.

The result of each apply (the list of changes and any warnings) shows in the repository's deploy log, like a build.

## Terraform provider

The Terraform provider is developed in the `terraform/` folder of the Cloudify repository and published from there. It has two resources:

- `cloudify_project`: a project, from a project file.
- `cloudify_secret`: a secret, so values stay out of the project file.

### Install it

The provider is on the [Terraform Registry](https://registry.terraform.io/providers/mathiassol/cloudify/latest) as `mathiassol/cloudify`. `terraform init` downloads it and checks its signature; nothing to build.

::: details Build it yourself instead
To try changes to the provider, build it from the `terraform/` folder (needs [Go](https://go.dev/dl/)) and point Terraform at it in `~/.terraformrc`:

```sh
git clone https://github.com/mathiassol/cloudify
cd cloudify/terraform
go build -o ~/terraform-providers/terraform-provider-cloudify .
```

```hcl
provider_installation {
  dev_overrides {
    "registry.terraform.io/mathiassol/cloudify" = "/home/you/terraform-providers"
  }
  direct {}
}
```

With `dev_overrides`, skip `terraform init` for this provider; Terraform warns that overrides are in effect.
:::

### Configure it

```hcl
terraform {
  required_providers {
    cloudify = { source = "mathiassol/cloudify" }
  }
}

provider "cloudify" {
  url = "https://console.example.dev"   # or the CLOUDIFY_URL environment variable
  # token: set CLOUDIFY_TOKEN instead of writing it here
}
```

The token is an access token from **Account → Access tokens**. See [users and permissions](/features/users-and-permissions#access-tokens). The provider acts with that token's permissions.

### cloudify_project

```hcl
resource "cloudify_project" "shop" {
  config = file("shop.cloudify.yaml")
  prune  = false
}
```

| Attribute | What it does |
|-----------|--------------|
| `config` | The project file, YAML or JSON: `file("shop.cloudify.yaml")` or `yamlencode({...})`. Required. |
| `prune` | Delete the project's pods and endpoints the file leaves out, with their volumes. Default `false`. |
| `allow_destroy` | Let `terraform destroy` delete the project, its pods and their data. Default `false`. |
| `id` | The project id (the file's `project` field). Read-only. |

Changes made in the console show up as a diff at the next `terraform plan`. Without `allow_destroy = true`, `terraform destroy` refuses to delete the project.

### cloudify_secret

```hcl
resource "cloudify_secret" "stripe" {
  name   = "STRIPE_KEY"
  scope  = "project"
  target = "shop/production"
  value  = var.stripe_key
}
```

| Attribute | What it does |
|-----------|--------------|
| `name` | The name pods refer to, such as `STRIPE_KEY`. Required. |
| `value` | The secret value (sensitive). Required. |
| `scope` | `global` (default), `project` or `pod` |
| `target` | For `project`: `shop` or `shop/production`. For `pod`: the pod name. |
| `description` | A description |

Changing `name`, `scope` or `target` replaces the secret.

## Limits

- A GitOps repository applies one project file. Several project files in one repository, and a preview on pull requests of what a change would do, are not available yet.
- Deleting a project does not remove its project-scoped secrets. Remove them by hand.
- Servers on older Cloudify versions do not answer the project file routes. [Update](/guide/updates) every server.

## Related

- [Compose and projects](/features/compose-and-projects)
- [Git deploys](/features/git-deploys)
- [Secrets and variables](/features/secrets-and-variables)
