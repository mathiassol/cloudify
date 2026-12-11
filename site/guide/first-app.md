# Deploy your first app

This walkthrough deploys a small website, looks at its logs and terminal, publishes it on your domain, and deletes it again. It takes about ten minutes. Each step shows the console and the CLI.

You need:

- Cloudify [installed](/guide/install) and the console open in your browser.
- Cloudflare connected (you chose "On my own domain" in the setup wizard, or connected it later under **Settings → General**). Without it you can still deploy and use the pod, but not publish it on a domain.
- For the CLI steps: the CLI [installed and signed in](/guide/cli).

The examples use the pod name `web` and the domain `example.dev`. Use your own domain.

## 1. Deploy the app

You can start from a template in the catalog or from any container image.

### From a template

The **Static website** template runs nginx and serves the files you upload.

In the console:

1. Open **Deploy**.
2. Under **Websites and apps**, pick **Static website**.
3. Set **Pod name** to `web`. Leave **Run on** at **Automatic** (Cloudify picks the server with the most free memory that can run the pod).
4. Click **Deploy**.

The console opens the pod's page. The pod is ready when its status shows it running.

With the CLI:

```sh
cloudify templates ls                       # what the catalog offers
cloudify templates show static-site         # its settings
cloudify deploy static-site --name web --wait
```

`--wait` waits until the pod is running and prints progress.

::: tip
For bigger apps with several services (Nextcloud, Vaultwarden, Immich and others), use **Apps** in the console or `cloudify apps deploy`. Those deploy as a project with one pod per service. See [App catalog](/features/catalog).
:::

### From any image

If you already know which image you want, create a pod from it directly.

In the console, open **Deploy**, choose **Custom pod**, and set the image, ports, volumes and environment yourself.

With the CLI:

```sh
cloudify pods create web --image nginx:alpine -p 80
```

`-p 80` tells Cloudify which port the app listens on. Add `-v /path` for each folder whose data must survive restarts. See [Pods](/features/pods) for all options.

## 2. Add some content

The Static website template serves the folder `/usr/share/nginx/html`. Put an `index.html` there.

In the console, open the pod's **Files** tab, go to `/usr/share/nginx/html` and use **Upload files**.

With the CLI:

```sh
echo '<h1>Hello from Cloudify</h1>' > index.html
cloudify cp ./index.html web:/usr/share/nginx/html/
```

The folder is a persistent volume, so the file stays when the pod restarts.

## 3. Look at the logs

In the console, open the **Logs** tab. New lines appear as they are written. You can pick how many lines of history to show, search, and download the log.

With the CLI:

```sh
cloudify logs web               # the last 200 lines
cloudify logs web -f            # keep streaming new lines
cloudify logs web --grep 404    # search the stored history (last 24 hours by default)
```

## 4. Open a terminal

In the console, open the **Terminal** tab. You get a shell inside the pod.

With the CLI:

```sh
cloudify shell web                              # interactive shell
cloudify exec web -- ls /usr/share/nginx/html   # run one command and print its output
```

You can also connect with your own SSH client: `cloudify ssh web`. See [Files, terminal and SSH](/features/files-terminal-ssh).

## 5. Publish it on your domain

An endpoint gives the pod a public address. For a website, Cloudify creates the DNS record and routes HTTPS traffic through your Cloudflare Tunnel. You do not open any ports.

In the console:

1. On the pod's page, open the **Endpoints** tab and click **Add endpoint**.
2. Choose **Website (HTTP)**.
3. Enter the address, for example subdomain `web` on domain `example.dev`.
4. Set **Pod port** to `80`.
5. Click **Add endpoint**. The endpoint shows **Setting up**, then **Active**.

With the CLI:

```sh
cloudify endpoints add web.example.dev --pod web --port 80
```

You can also publish while deploying: `cloudify deploy static-site --name web --endpoint web.example.dev`.

Open `https://web.example.dev` in your browser. New DNS names usually work within a minute. To test from your computer the way a visitor would:

```sh
cloudify endpoints check web.example.dev
```

If the address already has a DNS record that Cloudify did not create, Cloudify asks before replacing it (`--replace-dns` in the CLI).

::: tip Private access
To reach a pod without publishing it, forward a port to your own computer:

```sh
cloudify forward web 8080:80    # then open http://localhost:8080
```

Nothing is published on the internet.
:::

For game servers, TCP and UDP endpoints, paths, redirects and passwords, see [Domains and endpoints](/features/domains-and-endpoints).

## 6. Delete it

When you are done, remove the endpoint first, then the pod.

In the console:

1. In the pod's **Endpoints** tab, open the endpoint's menu and choose **Remove endpoint**. The DNS record and routing are removed; the pod keeps running.
2. Open the pod's **More actions** menu and choose **Delete pod**. Type the pod's name to confirm.

With the CLI:

```sh
cloudify endpoints ls --pod web     # note the endpoint's ID
cloudify endpoints rm <id>
cloudify pods rm web                # asks for confirmation; add -y in scripts
```

::: warning
Deleting a pod deletes its volumes and everything in them. This cannot be undone. Take a [snapshot or backup](/features/backups) first if you might need the data.
:::

If a DNS record is left behind, the **DNS** page shows it as a leftover and can clean it up (`cloudify dns cleanup example.dev`).

## Next steps

- [Add more servers](/guide/add-servers) to your cluster.
- Learn the [concepts](/guide/concepts) behind pods, projects and endpoints.
- Set up [backups](/features/backups) and [notifications](/features/health-and-monitoring) before you trust Cloudify with real data.
