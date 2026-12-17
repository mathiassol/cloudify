# Security model

This page explains how Cloudify protects your cluster: how servers trust each other, what is encrypted, how updates are verified, how accounts are protected, what you as the owner should keep safe, and how to report a vulnerability.

## How servers trust each other

Every cluster has its own **certificate authority (CA)**, created on the first server during setup. Each server gets its own certificate from that CA.

- **Peer links** between servers use mutual TLS on port 7443: both sides show a certificate from the cluster CA. A machine without one cannot join the conversation.
- **Adding a server** needs a **join token**. The command from **Nodes → Add server** (or `cloudify nodes add`) works once and expires after an hour. Only a hash of the token is stored.
- The join command carries the **fingerprint of the cluster CA**. The new server checks that it is talking to your cluster before it sends or receives anything.
- The cluster's keys are sent to the new server **encrypted to a key it made just for joining**, so they are unreadable on the way, also when the join goes through Cloudflare.
- **Provider setup scripts** (**Nodes → Add server → Provider setup script**, `cloudify nodes add --script`) are reusable tokens. You choose how many servers and for how long they work, you can revoke them, and you can require your approval for each server (`cloudify nodes pending`, `cloudify nodes approve`).

See [add servers](/guide/add-servers) for the steps.

## How pods are kept apart

- Container pods run with Docker's default system call filter (seccomp) and default capabilities, and see only their own files. Sandboxes add gVisor's user-space kernel, and VMs a separate kernel; their install steps run in the same isolation.
- Pods cannot reach the cloud provider's metadata address (169.254.169.254), where setup scripts and their join tokens can be read.
- Files a pod controls are never followed out of its folders: Cloudify reads and writes pod volumes, logs, the console pipe, config files, snapshots and restores in a way that refuses links pointing outside.
- Options that reach into the server (privileged, host network, devices, capabilities, no seccomp filter) need the 'Advanced container options' permission.
- Using another pod's volume needs permission on that pod. Machine and global secrets can only be given to a pod by someone allowed to read every secret.

## What is encrypted

### Between servers

Servers talk over a built-in **WireGuard mesh** (UDP 51820). When no direct path works, the already-encrypted WireGuard packets travel through a Cloudflare tunnel; Cloudflare cannot read them. Pods cannot reach the mesh. See [networking](/features/networking) and [ports and paths](/reference/ports-and-paths).

### Stored data

Each cluster has a **master key**, stored on every server in `/var/lib/cloudify/keys/master.key` (readable by root only). Cloudify derives keys from it to encrypt (XChaCha20-Poly1305) and to sign (HMAC-SHA256).

Encrypted with it, so they never sit in the cluster state as plain text:

- [secrets](/features/secrets-and-variables);
- [registry](/features/registries) logins;
- the Cloudflare API token;
- Git access tokens and webhook secrets;
- notification channel credentials;
- backup destination credentials;
- single sign-on client secrets;
- authenticator app (TOTP) secrets.

[Off-site backups](/features/backups) are encrypted before they leave the server.

### On the web

The console and your apps are served over HTTPS: through Cloudflare Tunnel, or with Let's Encrypt certificates when you use direct HTTPS. See [domains and endpoints](/features/domains-and-endpoints).

## Servers that leave

A server you remove can no longer talk to the others: each server records the key of its certificate when it joins, and the others refuse certificates for unknown or removed servers, or with another key.

### Key rotation

Removing a server also **rotates the master key**, so the copy on the removed server's disk is useless for anything new:

1. One server creates a new master key (a new *generation*) and sends it to every remaining server, encrypted to each server's own key. Servers that are offline pick it up when they come back.
2. Once every remaining server holds it, the new key takes over. Everyone is signed out once, because sessions signed with the old key stop working. API tokens (the CLI's and automation's) keep working.
3. Every stored secret is encrypted again with the new key.

Older generations stay on the servers, so backups and old data still open. A server that joins later receives every generation.

You can also rotate on demand, for example after a laptop with a recovery file was lost:

```sh
cloudify system rotate-keys            # start and wait until it finishes
cloudify system rotate-keys --status   # generation, servers still missing the key, re-sealing
```

Only the owner can rotate. A rotation waits for every server, so a server that stays offline holds it up: bring it back or remove it.

What rotation does **not** do:

- It does not change the credentials a removed server could read before (secrets, Cloudflare and registry tokens). They are encrypted again, but whoever has that server's disk already knows them. Replace them at their source if you do not trust the removed server.
- It does not rotate the cluster CA. A removed server could still create certificates, but the other servers refuse them because they check each server's recorded key.
- The SSH gateway keeps its host key.

After a rotation, updates and rollbacks to versions from before 0.1.32 are refused, because those versions cannot read the new keys. Wipe a removed server all the same.

## Signed releases and updates

Every release is signed.

- The release manifest (`manifest.json`) is signed with Ed25519. Each Cloudify build carries the public key it trusts, and refuses a manifest whose signature does not match.
- The manifest lists the size and SHA-256 checksum of every file. A download that does not match is thrown away ("checksum mismatch (download corrupted or tampered)").
- The install script verifies the release signature and checksums too.
- An update tests the new binary first, switches, and then must pass health checks (pods running, endpoints reachable, tunnel and peers connected). If they fail, the server rolls back on its own.

Extra signing keys, for private or test release channels, can only come from the root-owned server configuration, not from the console. See [updates](/guide/updates).

## Account protection

- **No signup.** Accounts come only from the owner, an admin, an invite link or single sign-on you set up. See [users and permissions](/features/users-and-permissions).
- **Two-step verification is required for the owner.** Until it is set up, the owner's session can do nothing but set it up. You can require it for everyone in **Settings → General → Sign-in**.
- **Authenticator app codes** cannot be used twice. Turning it on gives 10 one-time recovery codes; only their hashes are stored.
- **Passkeys** (fingerprint, face, device PIN or security key) work as the second step or on their own.
- **Passwords** are stored as Argon2id hashes.
- **Rate limits.** After 5 failed sign-ins for one username from one address, further attempts are refused for 15 minutes. Password-protected endpoints are rate-limited too.
- **Sessions** last 7 days by default (Settings → General → Sign-in → Session length). Session cookies are `HttpOnly` and `SameSite=Strict`. You can sign out other devices under **Account → Devices**.
- **Access tokens** are stored only as hashes, can expire, and can be limited to some permissions.
- **Single sign-on** uses PKCE, a nonce and a sealed state cookie. People who sign in this way rely on the provider's second factor. See [single sign-on](/features/single-sign-on).
- **Least privilege.** Nobody can give out permissions they do not hold. Two permissions reach into the servers themselves and are worth guarding: **Server login (SSH)** (`nodes.ssh`, root on every server) and **Advanced container options** (`pods.advanced`).
- **Audit log.** Sign-ins, failed sign-ins and changes are recorded and can be exported. [Notifications](/features/health-and-monitoring) can alert you to SSH logins and unknown SSH keys.

## What the owner should keep safe

If every server is lost, these let you rebuild:

1. **The recovery file.** It holds the cluster's keys, users, settings, pods and backup plans, encrypted with a passphrase you choose (at least 12 characters). Download it under **Settings → Backups → Cluster recovery → Download recovery file**, or:
   ```sh
   cloudify system recovery-file -o cloudify-recovery.cfy
   ```
   Keep it, and the passphrase, outside Cloudify. You can also have Cloudify store a recovery file at a backup destination every day. See [recovery](/features/recovery).
2. **Off-site backups** of your pods' data. The recovery file does not contain pod data. See [backups](/features/backups).
3. **Your recovery codes** for two-step verification, from **Account → Sign-in & security**.

::: warning
The recovery file and `/var/lib/cloudify/keys/` contain the cluster's master key and CA. Anyone who has them can read your secrets and pretend to be one of your servers. Store them like you would store a root password.
:::

## Report a vulnerability

Please do not open a public issue for a security problem. Follow the instructions in [SECURITY.md](https://github.com/mathiassol/cloudify/blob/main/SECURITY.md) in the Cloudify repository.

## Related

- [Users and permissions](/features/users-and-permissions)
- [Ports and paths](/reference/ports-and-paths)
- [Recovery](/features/recovery)
