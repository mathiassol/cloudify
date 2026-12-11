# cloudify notify

Notification channels: Discord, Slack, Telegram, ntfy, webhooks, email

Also: `notifications`

## cloudify notify add

Add a channel (sends a test first)

```sh
cloudify notify add <discord|slack|telegram|ntfy|webhook|email> [flags]
```

Examples:

```sh
cloudify notify add discord --url https://discord.com/api/webhooks/…
cloudify notify add ntfy --url https://ntfy.sh/my-secret-topic --min critical
cloudify notify add telegram --token 123:ABC --chat-id 42 --categories pods,servers
cloudify notify add email --smtp-host smtp.example.com --smtp-user me --smtp-password … --from cloudify@example.com --to me@example.com
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--categories` |  | only these: pods,endpoints,servers,disk,backups,updates,security (default: everything) |
| `--chat-id` |  | Telegram chat id |
| `--from` |  | sender address |
| `--min` | `warning` | minimum importance: info \| warning \| critical |
| `--name` |  | channel name |
| `--no-recoveries` |  | do not send 'back to normal' messages |
| `--personal-relay` |  | email: also send people's personal email notifications through this SMTP server |
| `--quiet` |  | quiet hours, e.g. 22:00-07:00: only critical alerts are sent then |
| `--signing-secret` |  | webhook HMAC signing secret |
| `--smtp-host` |  | SMTP server |
| `--smtp-password` |  | SMTP password |
| `--smtp-port` |  | SMTP port (default 587, 465 for --smtp-tls tls) |
| `--smtp-tls` | `starttls` | starttls \| tls \| none |
| `--smtp-user` |  | SMTP username |
| `--to` |  | recipients, comma separated |
| `--token` |  | Telegram bot token or ntfy access token |
| `--tz` | `UTC` | time zone for --quiet, e.g. Europe/Oslo |
| `--url` |  | webhook / topic URL (discord, slack, ntfy, webhook) |

## cloudify notify history

Recent notifications from every server

```sh
cloudify notify history
```

## cloudify notify ls

List channels

```sh
cloudify notify ls
```

## cloudify notify mine

Your own notification channels: alerts about what you can see, sent only to you

### cloudify notify mine add

Add a channel for yourself (sends a test first)

```sh
cloudify notify mine add <email|telegram|ntfy|discord|slack|webhook> [flags]
```

Examples:

```sh
cloudify notify mine add email --to me@example.com --projects shop
cloudify notify mine add ntfy --url https://ntfy.sh/my-secret-topic --min critical
cloudify notify mine add telegram --token 123:ABC --chat-id 42 --pods web,api
```

Flags:

| Flag | Default | Meaning |
|---|---|---|
| `--categories` |  | only these: pods,endpoints,servers,disk,backups,updates,security |
| `--chat-id` |  | Telegram chat id |
| `--min` | `warning` | minimum importance: info \| warning \| critical |
| `--name` |  | channel name |
| `--pods` |  | only alerts about these pods |
| `--projects` |  | only alerts about pods in these projects |
| `--to` |  | your email address (email) |
| `--token` |  | Telegram bot token or ntfy access token |
| `--url` |  | https URL (ntfy topic, Discord, Slack or webhook) |

### cloudify notify mine ls

List your channels

```sh
cloudify notify mine ls
```

### cloudify notify mine rm

Delete one of your channels

```sh
cloudify notify mine rm <channel>
```

### cloudify notify mine test

Send yourself a test message

```sh
cloudify notify mine test <channel>
```

## cloudify notify rm

Delete a channel

```sh
cloudify notify rm <channel>
```

## cloudify notify test

Send a test message

```sh
cloudify notify test <channel>
```

