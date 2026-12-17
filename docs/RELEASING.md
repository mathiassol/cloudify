# Releasing Cloudify

Every release is built and signed by GitHub Actions. Running clusters see it within ~6 hours
(or immediately via *Check now* / `cloudify system check`) and update with one click.

## Cut a release

```sh
cp release/notes/TEMPLATE.yaml release/notes/v0.2.0.yaml   # describe the release
$EDITOR release/notes/v0.2.0.yaml
git add release/notes/v0.2.0.yaml && git commit -m "release: v0.2.0"
scripts/release.sh 0.2.0                                     # tests, tags, pushes
gh run watch                                                 # CI builds, signs, publishes
```

Versions are semver. A tag with a suffix (`v0.3.0-beta.1`) is published as a pre-release and only
offered to clusters on the `beta` channel (`"updateChannel": "beta"` in `/etc/cloudify/cloudifyd.json`).

## The notes file is the contract with users

| Field | Effect |
|---|---|
| `priority` | `low` · `normal` · `high` · `critical` — critical/security updates get a banner users cannot dismiss |
| `security` | Marks a security fix everywhere (console, CLI, GitHub) |
| `summary` / `notes` | Shown in the update card and on the GitHub release |
| `minUpgradeFrom` | Oldest version allowed to update directly (forces stepping stones for big changes) |
| `impact.pods` | `none` (default) · `vm-restart` · `restart` — be honest; it drives the downtime promise |
| `impact.stateMigration` | Stored data changes format → state is backed up before switching and restored on rollback |
| `impact.extraDowntimeSeconds` | Extra per-server console downtime (slow migrations) |
| `impact.notes` | Plain-words explanation next to the downtime estimate |

Users see an exact downtime statement computed from these fields and their topology: with 2+
servers the console has no downtime (rolling); a single server pauses ~3 s (+ extra); pods keep
running unless `impact.pods` says otherwise; kernel-forwarded game/TCP ports keep their connections.

## How an update runs on each server

1. **Download** the daemon + CLI for its architecture; verify the Ed25519-signed manifest and SHA-256.
2. **Self-test** the new binary against a copy of the state database.
3. **Back up** state if `stateMigration`; record a **baseline** (running pods, reachable endpoints,
   tunnel, peers); write the update journal; arm a **guard** timer that runs the *old* binary.
4. **Switch** `/usr/local/bin/cloudifyd` → `/var/lib/cloudify/versions/<new>/cloudifyd` and restart.
   Pods (containerd, VM scopes), the tunnel connector (own systemd unit) and kernel port-forwards
   are not part of the daemon and keep running.
5. **Probation** (4 min max): the new version must restore the baseline. Pass → commit.
   Fail → switch back (restoring state if backed up) and restart. Crash/hang → the guard does it.
6. Next server. Any rollback stops the plan; untouched servers stay where they are.

Previous versions stay in `/var/lib/cloudify/versions` (newest 4 + current + previous), so
`cloudify system rollback` is instant and any older release can be installed (`cloudify system update 0.1.0`).

## Signing key

- Public key: `internal/update/pubkey.go` (compiled into every binary).
- Private key: the `CLOUDIFY_RELEASE_KEY` repository secret, plus an offline backup kept by the
  maintainer (`~/.cloudify-release-signing.key`). **Never commit it.**
- Rotation: add the new public key to `PublicKeys` in `internal/update/manifest.go`, release once
  signed with the *old* key (so existing clusters learn the new key), then switch the secret.

## Testing updates

```sh
bash test/e2e/build-test-releases.sh   # local channel 0.1.0–0.1.3 (healthy, unhealthy, crashing), test key
bash test/e2e/update-e2e.sh            # two fresh VMs: rolling update, auto-rollbacks, measured downtime
```

## Before every release

Run these in the lab (root on a Linux host with KVM, e.g. WSL2) on the commit you will tag:

```sh
bash test/e2e/build-test-releases.sh               # add CLOUDIFY_TEST_TARGETS=linux-amd64,linux-arm64 for arm64
bash test/e2e/platforms-e2e.sh                     # Debian 12/13, Ubuntu 22.04/24.04: install, pods, reboot, update
ARCH=arm64 DISTROS=ubuntu2404 bash test/e2e/platforms-e2e.sh   # arm64 (emulated on x86: slow)
bash test/e2e/upgrade-e2e.sh                       # every published release -> this source, with its state
```

Before a release with big changes, also run the soak test (two hours by default):

```sh
bash test/e2e/soak-e2e.sh                          # DURATION=<seconds> to change it
```

After publishing, the `platforms` workflow installs the previous release on every
supported OS (amd64 and arm64 runners) and updates it to the new one through the real
signed channel. A failure there means: stop recommending the update and fix it.
Check its result before the rolling update of the real cluster
(`gh run list --workflow platforms --limit 1`); it starts a few minutes after the
release workflow finishes.

### Lab disk space

Every e2e script cleans up after itself: on success its VM disks are deleted
(`KEEP=1` keeps them), and at start `test/e2e/lab-clean.sh` removes labs that are
idle, stores each VM base image once (hard links in `/root/cfy-cache`), drops old
source copies and caps Go's caches at 5 GB. A failed run keeps its VMs for
debugging until nothing in its lab changed for a day. Run
`bash test/e2e/lab-clean.sh --all` to stop and clean every lab at once.

## Terraform provider

The provider lives in `terraform/` and is published to the Terraform Registry from
[mathiassol/terraform-provider-cloudify](https://github.com/mathiassol/terraform-provider-cloudify),
which holds a copy of that folder. To release a new provider version:

```sh
gh workflow run terraform-provider -f version=0.1.1
```

The workflow copies `terraform/` there (module path renamed, Registry docs generated from
the schema), tags it, and that repository's release workflow builds, signs and releases
it; the Registry picks it up within minutes. Provider versions are independent of
Cloudify's.

Signing key: RSA 4096, fingerprint `6C3F2BB85E08AD0D9FFEB608F1066280EA1EE8EC`. Its private
key and passphrase are the provider repository's `GPG_PRIVATE_KEY` and `PASSPHRASE` secrets,
with an offline copy in `C:\Users\mathi\.cloudify-terraform-gpg` (back it up). The public
key is registered on the `mathiassol` namespace in HCP Terraform (app.terraform.io → Registry → Public
namespaces → Settings → New GPG Key); publishing to the Registry happens there too, not on
registry.terraform.io. The main
repository pushes with the `PROVIDER_DEPLOY_KEY` secret (a write deploy key on the provider
repository).
