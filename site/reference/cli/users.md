# cloudify users

Manage user accounts

## cloudify users grant

Give a user permissions, e.g. pods.*@pod:mc

```sh
cloudify users grant <user> <action[@resource]>...
```

Examples:

```sh
cloudify users grant alex pods.*@pod:mc endpoints.view@pod:mc
```

## cloudify users ls

List users

```sh
cloudify users ls
```

## cloudify users revoke

Remove permissions from a user

```sh
cloudify users revoke <user> <action[@resource]>...
```

Examples:

```sh
cloudify users grant alex pods.*@pod:mc endpoints.view@pod:mc
```

