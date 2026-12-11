# Users and permissions

This page covers who can sign in to your cluster and what each person may do: accounts, two-step verification, permissions (grants), roles, project access, sharing a single pod, access tokens and the audit log.

## Accounts: no signup

Nobody can create an account on their own. Accounts come from one of three places:

- **The owner** is created during setup. The owner can do everything and cannot be limited.
- **Someone with the "Manage users" permission** adds a user with a username and an initial password (console: **Users → Add user**).
- **An invite link**: a one-time link that creates an account with exactly the permissions you chose. You create these on the **Invites** page or from a pod's **Share** dialog.

A third way is [single sign-on](/features/single-sign-on), if you set it up.

### Invite links

An invite link works once. It is valid for 72 hours by default and for at most 30 days.

```sh
cloudify invites create --note "Alex (minecraft)" --grant 'pods.*@pod:mc'
cloudify invites create --note "Sam" --grant pods.view@pod:web --hours 24 --require-2fa
```

| Flag | What it does |
|------|--------------|
| `--note` | Who it is for (only people who manage invites see it) |
| `--grant` | A permission, `action[@resource]`; repeat for more |
| `--hours` | How long the link is valid (default 72) |
| `--require-2fa` | The new account must set up two-step verification |

In the console, **Invites → Create invite** lets you pick roles and direct permissions, the expiry and whether two-step verification is required.

## Two-step verification

Each person sets this up under **Account → Sign-in & security**.

- **Authenticator app (TOTP)**: a 6-digit code from an app on your phone, asked for at sign-in. Turning it on gives you 10 one-time **recovery codes**. Save them; they are shown only once. You can make new ones later under **Recovery codes**.
- **Passkeys**: sign in with your fingerprint, face, device PIN or a security key. A passkey works as the second step after your password, or on its own.

Two-step verification is **required for the owner**. Until the owner has set it up, the console only allows finishing that setup.

You can also require it:

- for everyone: **Settings → General → Sign-in → Require two-step verification for everyone**;
- for one person: **Users → (person) → Require two-step verification**, or `--require-2fa` on an invite.

If someone loses their phone and their recovery codes, an admin can use **Reset two-step verification** on their user page.

::: tip
The same panel sets the **Session length**: how long a browser stays signed in (default 7 days, between 1 hour and 90 days). It applies to new sign-ins.
:::

Sign-in attempts are rate-limited: after 5 failed attempts for one username from one address, further attempts are refused for 15 minutes. Failed sign-ins are recorded in the audit log.

## Permissions are grants

A permission is a **grant**: an action on a resource, written `action@resource`.

```text
pods.files.write@pod:mc      write files in the pod mc
pods.*@pod:mc                every pod action on mc
pods.view@project:shop       see every pod in the project shop
endpoints.view               see endpoints everywhere (no @ means everything)
```

- An action can end in `.*` to cover a group (`pods.*`), or be `*` for everything.
- A resource is `*`, `pod:<name>`, `pod:*`, `project:<name>` or `project:<name>/<environment>`.
- A grant on a project or environment covers the pods in it, now and later.

You give grants directly to a person, or through a role. Nobody can hand out more than they hold: you can only grant actions you have yourself, on resources you have them on.

```sh
cloudify grants                                   # every action you can grant
cloudify users grant alex pods.files.write@pod:mc pods.terminal@pod:mc
cloudify users revoke alex pods.terminal@pod:mc
cloudify whoami                                   # your own permissions
```

### All actions

These are all the actions Cloudify knows. Actions marked "pod or project" can be limited to one pod (`pod:<name>`) or to a project or environment. The others apply to the whole cluster.

| Action | What it allows | Scope |
|--------|----------------|-------|
| `pods.view` | See pods, their status and stats | pod or project |
| `pods.create` | Create and deploy new pods | cluster or project |
| `pods.manage` | Edit, start, stop and restart pods | pod or project |
| `pods.delete` | Delete pods and their data | pod or project |
| `pods.logs` | Read pod console output | pod or project |
| `pods.power` | Start, stop and restart pods without changing their settings | pod or project |
| `pods.console` | Type commands into a game server console (not a shell) | pod or project |
| `pods.terminal` | Open a shell or run commands inside pods (includes SSH) | pod or project |
| `pods.files.read` | Browse and download pod files | pod or project |
| `pods.files.write` | Upload, edit and delete pod files | pod or project |
| `pods.advanced` | Advanced container options: privileged mode, host network, devices, GPUs, extra capabilities | cluster |
| `templates.manage` | Add and remove custom app templates | cluster |
| `endpoints.view` | See public domains and ports | pod or project |
| `endpoints.manage` | Publish pods on your domains | pod or project |
| `secrets.view` | List secret names (never values) | pod or project |
| `secrets.write` | Create, change and delete secrets | pod or project |
| `secrets.reveal` | Read secret values in plain text | pod or project |
| `projects.access` | Decide who can use a project or environment (only with permissions you hold) | project |
| `nodes.view` | See servers and their hardware | cluster |
| `nodes.manage` | Add, cordon and remove servers | cluster |
| `nodes.ssh` | Server login: their SSH keys are installed on every server and can log in as root | cluster |
| `users.view` | See user accounts and their permissions | cluster |
| `users.manage` | Create, edit and disable users, and assign grants you hold yourself | cluster |
| `roles.manage` | Create and edit roles | cluster |
| `invites.manage` | Create one-time invite links | cluster |
| `audit.view` | Read the audit log | cluster |
| `settings.manage` | Change cluster-wide settings | cluster |
| `system.update` | Install updates, roll back or switch Cloudify versions | cluster |

::: warning
`pods.advanced` and `nodes.ssh` reach into the servers themselves. Give them only to people you would give root on your servers.
:::

## Roles

A role is a named set of grants. Give a person a role and they get all its grants; change the role and everyone with it changes too.

Create and edit roles on the **Roles** page. On the command line you can list them:

```sh
cloudify roles ls
```

A person's page (**Users → person**) shows their roles, their direct permissions and the **Effective permissions** that result.

## Project and environment access

For a team, it is easier to give access to a whole [project](/features/compose-and-projects) than to each pod. There are three levels:

| Level | What it includes |
|-------|------------------|
| **Viewer** | See pods, logs, endpoints and secret names |
| **Developer** | Also create, change, start and stop pods, use the terminal and files, set secrets and endpoints |
| **Admin** | Also delete pods, read secret values and decide who else gets access |

None of the levels include `pods.advanced`.

In the console, open the project and use the **People** panel. Choose the person, **Where** (the whole project or one environment) and the **Access** level.

```sh
cloudify projects share shop ann --level developer
cloudify projects share shop bob --env staging --level admin
cloudify projects access shop            # who can use it, and through which roles
cloudify projects unshare shop bob --env staging
```

Removing someone from a project only removes what was given there. Access they have through roles stays.

## Sharing one pod

Every pod has a **Share** button. It gives someone access to just that pod; they do not see your other pods or servers. Pick what they can do:

| Preset | What it allows |
|--------|----------------|
| **Full access** | Everything for this pod: start and stop, settings, files, terminal, logs and delete. Can see its endpoints. |
| **Game server** | Start, stop and restart, type console commands, read logs and manage files. Cannot change settings, open a shell or delete the pod. |
| **Files & terminal** | Upload and edit files, use the terminal and read logs. Cannot change settings, stop or delete the pod. |
| **View only** | See the pod's status and read its logs. |
| **Custom** | Pick exactly which permissions they get on this pod. |

Then choose **How to share**:

- **Invite link**: a link for someone without an account. Choose when it expires (1, 3 or 7 days).
- **Existing user**: give the access to someone who already has an account.

The dialog also lists **People with access** and lets you remove them. The "Game server" preset is described further on the [game servers](/features/game-servers) page.

The same grants from the command line:

```sh
cloudify invites create --note "friend" --grant 'pods.*@pod:mc' --grant endpoints.view@pod:mc
cloudify users grant alex pods.view@pod:mc pods.logs@pod:mc pods.power@pod:mc pods.console@pod:mc \
  pods.files.read@pod:mc pods.files.write@pod:mc
```

## Access tokens

Access tokens let the CLI and scripts act as you. You rarely make one by hand: `cloudify login` creates one after you approve it in the browser.

For a script or the [Terraform provider](/features/config-as-code), go to **Account → Access tokens → Create access token**:

- **Name**: where it will be used, for example "backup script".
- **Expires after**: how long it stays valid.
- **Limit what this token can do**: without limits the token can do everything you can. With limits it only gets the grants you pick.

The token is shown once. Send it as `Authorization: Bearer <token>`, or use it with the CLI:

```sh
cloudify login https://console.example.dev --token cfy_pat_...
```

The **Devices** tab of your account lists the browsers where you are signed in, and lets you sign them out.

## The audit log

Cloudify records who did what, and when: sign-ins and failed sign-ins, changes to users, roles and grants, pod and endpoint changes, imports and more. Reading it needs `audit.view` on everything.

In the console, open **Audit log** and type in the filter box to narrow it by user, event, target or IP. **Export** downloads the log as CSV or NDJSON; choose the **Period**, the **Number of events** and, optionally, **Only about** one target (such as `pod:web`, or `project:shop` for a project with its environments and pods).

```sh
cloudify audit --since 24h
cloudify audit --actor ann --action pod.
cloudify audit --target project:shop --since 30d --format csv -o shop-audit.csv
```

| Flag | What it does |
|------|--------------|
| `--since`, `--until` | Time range: `24h`, `7d`, `2026-12-01` or RFC 3339 |
| `--actor` | Only this user name |
| `--action` | An exact action, or a prefix ending in `.` (such as `pod.`) |
| `--target` | An exact target; `project:<name>` includes its environments and pods |
| `--search` | Free text in actions, targets and details |
| `--format` | `csv` or `ndjson`, to download instead of showing a table |
| `-o`, `--output` | File to write the download to |
| `--limit` | Most entries (default 200; 100 000 for downloads) |

## Limits

- There is no audit view limited to one project yet: project admins cannot read the audit log unless they have `audit.view` on everything.
- Servers on older Cloudify versions do not apply project grants. People get less access there, not more. [Update](/guide/updates) every server to use project access fully.

## Related

- [Single sign-on](/features/single-sign-on)
- [Secrets and variables](/features/secrets-and-variables)
- [Security model](/reference/security)
