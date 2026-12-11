# Single sign-on

Single sign-on lets people sign in to Cloudify with an account they already have: Google, Microsoft, GitHub, Authentik, Keycloak or any OpenID Connect provider. This page covers adding a provider, limiting who may sign in, giving roles from provider groups, and linking accounts.

Single sign-on is optional. Password, authenticator app and passkey sign-in keep working next to it.

## How it works

1. You register Cloudify at the provider and get a **client id** and **client secret**.
2. You add the provider in Cloudify. Its button appears on the sign-in page.
3. A person clicks the button, signs in at the provider, and comes back signed in to Cloudify.

Who gets in:

- **People who linked the provider** to their Cloudify account sign in to that account.
- With **Make an account for new people** (`--auto-create`), anyone the provider lets through gets a new account on first sign-in. Limit that with email domains or groups.
- Without it, someone with no linked account is turned away and told to link it first or ask an admin.

The provider checks the second factor. A person who signs in through single sign-on is not asked for a Cloudify authenticator code, so turn on two-step verification at the provider.

## Add a provider

You need the `settings.manage` permission.

### 1. Register Cloudify at the provider

Every provider asks for a **redirect URL** (also called callback URL). It is:

```text
https://console.example.dev/api/v1/auth/sso/<id>/callback
```

`<id>` is a short name you pick for the provider in Cloudify, such as `google` or `keycloak`. It cannot be changed later. The console shows the exact URL when you add the provider.

Where to register, as the console suggests:

| Provider | Where |
|----------|-------|
| Google | Google Cloud console → APIs & Services → Credentials → OAuth client ID (Web application) |
| GitHub | GitHub → Settings → Developer settings → OAuth Apps → New OAuth App |
| Microsoft | Microsoft Entra → App registrations → New registration (Web). Use your tenant id instead of `common` in the issuer to allow only your organization. |
| Authentik | Applications → Providers → OAuth2/OpenID. The issuer is shown on the provider page. |
| Keycloak | Realm → Clients → Create client (OpenID Connect, client authentication on). Add a "groups" mapper for group roles. |
| Any other | Any provider with OpenID Connect discovery (`/.well-known/openid-configuration`) |

### 2. Add it in Cloudify

In the console: **Settings → General → Single sign-on**. Choose the **Provider**, then fill in:

- **Id**: used in the redirect URL.
- **Button label**: what the sign-in page shows.
- **Issuer URL** (or **GitHub address**): filled in for Google, GitHub and Microsoft; copy it from Authentik, Keycloak or your provider otherwise.
- **Client id** and **Client secret** from the provider.
- **Make an account for new people**: create accounts on first sign-in.
- **Only these email domains**: only verified addresses at these domains may sign in.
- **Only these groups**: only members of these groups may sign in. For GitHub, these are organizations or `org/team`.
- **Roles from groups**: see below.
- **Extra scopes**: some providers send groups only when asked for a scope, often `groups`.
- **Show on the sign-in page**: switch the provider on or off.

With the CLI:

```sh
cloudify sso set google --client-id 123.apps.googleusercontent.com --client-secret-stdin \
  --auto-create --domain example.dev
cloudify sso ls
cloudify sso rm google
```

The ids `google`, `github` and `microsoft` fill in the provider's address for you. For Authentik, Keycloak or any other OpenID Connect provider, give `--issuer`:

```sh
cloudify sso set keycloak --issuer https://id.example.dev/realms/main \
  --client-id cloudify --client-secret-stdin --scope groups
```

| Flag | What it does |
|------|--------------|
| `--name` | Button label (default: the provider's name) |
| `--kind` | `oidc` or `github` (default `oidc`) |
| `--issuer` | OpenID Connect issuer URL, or a GitHub Enterprise address |
| `--client-id` | Client id from the provider |
| `--client-secret` | Client secret (kept when you leave it out) |
| `--client-secret-stdin` | Read the client secret from the terminal or stdin |
| `--scope` | Extra scopes, such as `groups` |
| `--groups-claim` | The ID token claim that holds the groups (default `groups`) |
| `--domain` | Only verified emails at these domains may sign in |
| `--group` | Only members of these groups may sign in (GitHub: `org` or `org/team`) |
| `--role` | `GROUP=ROLE`: give a role to a group's members; repeatable |
| `--auto-create` | Make accounts on first sign-in |
| `--disabled` | Save it switched off |

`cloudify sso set` prints the redirect URL to register at the provider. Removing a provider leaves linked accounts in place; they keep their other ways to sign in.

## Restrict who may sign in

Use these when **Make an account for new people** is on, so not everyone with a Google or GitHub account gets in:

- **Email domains** (`--domain example.dev`): the address must be verified by the provider and end in one of the domains.
- **Groups** (`--group admins`): the person must be in at least one of the groups.

## Give roles from groups

Groups at the provider can give [roles](/features/users-and-permissions#roles) in Cloudify. The mapping is applied again at **every sign-in**, so when someone leaves a group, they lose the role the next time they sign in.

In the console, **Roles from groups** takes one line per group:

```text
admins = admin
developers = developer, viewer
* = viewer
```

`*` means everyone who signs in through this provider. You type role names; the console stores the role.

With the CLI, `--role` takes a group and a role's name or id (`cloudify roles ls` lists your roles):

```sh
cloudify sso set keycloak --issuer https://id.example.dev/realms/main --client-id cloudify \
  --client-secret-stdin --scope groups --role admins=operators --role '*=readers'
```

You can only map roles whose permissions you hold yourself.

Where groups come from:

- **OpenID Connect providers** send them in the ID token claim `groups` (change it with `--groups-claim`). Many providers only send groups when you add the `groups` scope, and Keycloak needs a groups mapper.
- **GitHub** groups are the person's organizations (`my-org`) and teams (`my-org/platform`).

Roles given through single sign-on come in addition to roles given on the person's user page.

## Link an existing account

People who already have a Cloudify account link a provider themselves: **Account → Sign-in & security → Sign in with**. They must be signed in to Cloudify first. After linking, the provider button signs them in to that account.

One provider account can only be linked to one Cloudify account. A person can remove a link from the same panel, unless it is their only way to sign in; in that case, they set a password first.

## Limits

- Single sign-on is verified against Dex (a real OpenID Connect provider) and a stand-in for GitHub's API. It has not yet been run against the real Google, GitHub and Microsoft.
- Servers on older Cloudify versions do not answer the single sign-on routes. [Update](/guide/updates) every server.

## Related

- [Users and permissions](/features/users-and-permissions)
- [Security model](/reference/security)
