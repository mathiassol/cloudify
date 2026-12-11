# cloudify sso

Single sign-on: let people sign in with Google, GitHub, Microsoft, Authentik, Keycloak or any OpenID Connect provider

## cloudify sso ls

List sign-in providers

```sh
cloudify sso ls
```

## cloudify sso rm

Remove a sign-in provider (linked accounts keep their other sign-ins)

```sh
cloudify sso rm <id>
```

## cloudify sso set

Add or change a sign-in provider

```sh
cloudify sso set <id> [flags]
```

```text
Add or change a sign-in provider. Register Cloudify at the provider first, with the
redirect URL https://<your console>/api/v1/auth/sso/<id>/callback.

The ids google, github and microsoft fill in the provider's address. For Authentik,
Keycloak or any other OpenID Connect provider, give --issuer.

People sign in to accounts they linked on their account page. With --auto-create,
anyone the provider lets through gets an account; limit that with --domain or --group.
--role maps a provider group to a Cloudify role at every sign-in ('*' means everyone).
```

Examples:

```sh
cloudify sso set google --client-id 123.apps.googleusercontent.com --client-secret-stdin --auto-create --domain example.com
cloudify sso set keycloak --issuer https://id.example.com/realms/main --client-id cloudify --client-secret … --scope groups --role admins=admin --role '*=viewer'
cloudify sso set github --client-id Iv1.abc --client-secret … --auto-create --group my-org --role my-org/platform=admin
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--auto-create` |  | make accounts on first sign-in |
| `--client-id` |  | client id from the provider |
| `--client-secret` |  | client secret from the provider (kept when omitted) |
| `--client-secret-stdin` |  | read the client secret from stdin |
| `--disabled` |  | save it switched off |
| `--domain` |  | only verified emails at these domains may sign in |
| `--group` |  | only members of these groups may sign in (GitHub: org or org/team) |
| `--groups-claim` |  | ID token claim with the groups (default groups) |
| `--issuer` |  | OpenID Connect issuer URL (or a GitHub Enterprise address) |
| `--kind` |  | oidc \| github (default oidc) |
| `--name` |  | button label (default: the provider's name) |
| `--role` |  | GROUP=ROLE: give a role to a group's members ('*' = everyone); repeatable |
| `--scope` |  | extra scopes, e.g. groups |

