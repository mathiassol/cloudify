# Security policy

Cloudify runs other people's servers, so security problems in it matter. Thank you for
reporting them privately.

## Reporting a vulnerability

Report it through GitHub: open
[a private security advisory](https://github.com/mathiassol/cloudify/security/advisories/new)
on this repository. Only the maintainers can see it.

Please do not open a public issue, pull request or discussion for a vulnerability.

A good report says:

- What an attacker can do, and what they need first (an account? which permission? network
  access to a server's peer port?).
- The Cloudify version (`cloudify system status` or Settings → Updates) and how you found it.
- Steps or a proof of concept, against your own installation.

## What happens next

- You get a reply within a week, saying whether we can reproduce it.
- We fix confirmed problems in a new release. Its notes are marked as a security release, so
  every cluster shows the update as important and offers it straight away.
- We publish the advisory once the fix is out, and credit you there unless you prefer not.

## Supported versions

Only the latest release gets security fixes. Updating is one click (or
`cloudify system update`) and rolls back on its own if a server fails its health checks, so
staying current is the supported way to stay safe.

## Scope

In scope: the `cloudifyd` server, the `cloudify` CLI, the web console, the installer
(`scripts/install.sh`), the release signing and update process, and the Terraform provider in
`terraform/`.

Out of scope:

- Problems in the apps you run as pods, or in their images.
- Attacks that need root on a server, or the cluster's private keys.
- Findings from automated scanners without a way to exploit them.
- Denial of service by flooding a server with traffic.

## Testing

Test only against servers you own. Do not access other people's data, and stop as soon as
you have shown the problem.

## How Cloudify protects itself

The [security model](https://mathiassol.github.io/cloudify/reference/security) page in the
documentation explains how servers trust each other, what is encrypted, and how releases are
signed and verified.
