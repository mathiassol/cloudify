# cloudify ssh

SSH into a pod (uses your ssh client; falls back to the built-in terminal)

```sh
cloudify ssh <pod> [-- ssh-args...]
```

Examples:

```sh
cloudify ssh mc
cloudify ssh web -- -L 8080:localhost:80     # forward a pod port
cloudify ssh-config >> ~/.ssh/config && scp file.txt cfy-mc:/data/
```

