# cloudify dns

See, add and clean up DNS records in your Cloudflare zones

## cloudify dns add

Add a record (mail, domain verification, …): not proxied unless --proxied

```sh
cloudify dns add <zone> <TXT|MX|CNAME|A|AAAA> <name> <value> [flags]
```

```text
Adds a record to one of your Cloudflare zones. The name is "@" for the zone itself,
a label such as "_dmarc" or "sel._domainkey", or a full name. Adding a record that
already exists changes nothing. Records you add are yours: Cloudify never changes
them, and "cloudify dns rm" deletes them.
```

Examples:

```sh
cloudify dns add example.com TXT @ "v=spf1 include:_spf.tem.scaleway.com -all"
cloudify dns add example.com TXT _dmarc "v=DMARC1; p=none"
cloudify dns add example.com TXT sel._domainkey "v=DKIM1; k=rsa; p=MIIB…"
cloudify dns add example.com MX @ mx.example.net --priority 10
cloudify dns add example.com CNAME www example.github.io
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--priority` | `10` | MX priority (lower is preferred) |
| `--proxied` |  | send traffic through Cloudflare (A, AAAA and CNAME only) |
| `--ttl` |  | time to live in seconds (default: automatic) |

## cloudify dns cleanup

Delete records Cloudify created for things that no longer exist

```sh
cloudify dns cleanup <zone>
```

## cloudify dns ls

List zones, or the records of one zone and who owns them

```sh
cloudify dns ls [zone]
```

## cloudify dns rm

Delete a record (records in use by Cloudify are protected)

```sh
cloudify dns rm <zone> <record-id>
```

