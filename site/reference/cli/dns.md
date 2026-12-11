# cloudify dns

See and clean up DNS records in your Cloudflare zones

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

