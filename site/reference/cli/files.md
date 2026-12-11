# cloudify files

Browse and edit pod files

Also: `fs`

## cloudify files cat

Print a file

```sh
cloudify files cat <pod>:<path>
```

## cloudify files ls

List a directory

```sh
cloudify files ls <pod>:<path>
```

## cloudify files mkdir

Create a directory

```sh
cloudify files mkdir <pod>:<path>
```

## cloudify files mv

Move/rename a file

```sh
cloudify files mv <pod>:<from> <to>
```

## cloudify files rm

Delete a file or folder (recursive)

```sh
cloudify files rm <pod>:<path>
```

## cloudify files write

Write stdin to a file

```sh
cloudify files write <pod>:<path>
```

Examples:

```sh
echo 'motd=Hello' | cloudify files write mc:/data/server.properties
```

