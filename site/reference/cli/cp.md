# cloudify cp

Copy files/folders between this computer and a pod (pod:/path)

```sh
cloudify cp <src> <dst>
```

Examples:

```sh
cloudify cp ./mods/create.jar mc:/data/mods/
cloudify cp ./site web:/usr/share/nginx/html
cloudify cp mc:/data/world ./backup/world
```

