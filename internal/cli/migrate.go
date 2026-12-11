package cli

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type migrateJob struct {
	ID    string   `json:"id"`
	Kind  string   `json:"kind"`
	State string   `json:"state"`
	Error string   `json:"error"`
	Pods  []string `json:"pods"`
	Steps []struct {
		Name    string `json:"name"`
		State   string `json:"state"`
		Message string `json:"message"`
	} `json:"steps"`
}

func migrateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "migrate", Short: "Bring things over: game server eggs and panels, Docker containers, Coolify, Dokploy, CapRover, Portainer"}
	cmd.AddCommand(migrateEggCmd(), migratePteroCmd(), migrateDockerCmd(), migratePlatformCmd(), migrateJobCmd())
	return cmd
}

// secretFlag reads a key from a flag, else an environment variable.
func secretFlag(v, env string) string {
	if v != "" {
		return v
	}
	return os.Getenv(env)
}

func migrateEggCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "egg <url|file.json>",
		Short: "Import a Pterodactyl or Pelican egg as a template",
		Long: `Turns an egg into a Cloudify template: its variables become settings, its install
script runs once before the first start, and its console works in Cloudify. Deploy it
with cloudify deploy egg-<name>.`,
		Example: `  cloudify migrate egg https://raw.githubusercontent.com/pelican-eggs/minecraft/main/java/paper/egg-paper.json
  cloudify migrate egg ./egg-valheim.json
  cloudify deploy egg-paper --name survival --set port=25565 --set eula=true`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]string{}
			if strings.HasPrefix(args[0], "https://") {
				body["url"] = args[0]
			} else {
				b, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				body["egg"] = string(b)
			}
			var res struct {
				Template struct {
					ID     string `json:"id"`
					Name   string `json:"name"`
					Params []struct {
						Key   string `json:"key"`
						Label string `json:"label"`
					} `json:"params"`
				} `json:"template"`
			}
			if err := c.Do(cmd.Context(), "POST", "/migrate/eggs", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				fmt.Printf("Added template %s (%s).\nSettings:", res.Template.ID, res.Template.Name)
				for _, p := range res.Template.Params {
					fmt.Printf(" %s", p.Key)
				}
				fmt.Printf("\nDeploy it: cloudify deploy %s --name <server> --set port=25565\n", res.Template.ID)
			})
		},
	}
}

func migratePteroCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "pterodactyl", Aliases: []string{"pelican"}, Short: "Import servers from a Pterodactyl or Pelican panel"}
	var panelURL, appKey, clientKey string
	flags := func(c *cobra.Command) {
		c.Flags().StringVar(&panelURL, "url", "", "the panel's address, e.g. https://panel.example.com")
		c.Flags().StringVar(&appKey, "app-key", "", "an application API key, ptla_… (or CLOUDIFY_PANEL_APP_KEY)")
	}
	scan := &cobra.Command{
		Use: "scan", Short: "List the panel's servers and what each becomes",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Servers []struct {
					ID       int      `json:"id"`
					Name     string   `json:"name"`
					Pod      string   `json:"pod"`
					Egg      string   `json:"egg"`
					Port     int      `json:"port"`
					MemoryMB int      `json:"memoryMB"`
					Notes    []string `json:"notes"`
				} `json:"servers"`
			}
			body := map[string]string{"url": panelURL, "appKey": secretFlag(appKey, "CLOUDIFY_PANEL_APP_KEY")}
			if err := c.Do(cmd.Context(), "POST", "/migrate/pterodactyl/scan", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "SERVER", "POD", "EGG", "PORT", "MEMORY")
				for _, s := range res.Servers {
					fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%d MB\n", s.ID, s.Name, s.Pod, s.Egg, s.Port, s.MemoryMB)
				}
				w.Flush()
				for _, s := range res.Servers {
					for _, n := range s.Notes {
						fmt.Printf("%s: %s\n", s.Name, n)
					}
				}
			})
		},
	}
	flags(scan)
	var servers []string
	var node string
	var copyFiles, stopSource, start, follow bool
	imp := &cobra.Command{
		Use:   "import",
		Short: "Import servers (with their files) onto a Cloudify server",
		Example: `  cloudify migrate pterodactyl import --url https://panel.example.com --app-key ptla_… --client-key ptlc_… \
      --server 7 --server 9=lobby --node server2 --stop-source --start --follow`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var choice []map[string]any
			for _, s := range servers {
				id, pod, _ := strings.Cut(s, "=")
				n, err := strconv.Atoi(id)
				if err != nil {
					return fmt.Errorf("--server takes a panel server id (from scan), optionally =pod-name")
				}
				choice = append(choice, map[string]any{"id": n, "pod": pod})
			}
			body := map[string]any{"url": panelURL, "appKey": secretFlag(appKey, "CLOUDIFY_PANEL_APP_KEY"), "clientKey": secretFlag(clientKey, "CLOUDIFY_PANEL_CLIENT_KEY"),
				"servers": choice, "node": node, "copyFiles": copyFiles, "stopSource": stopSource, "start": start}
			var res struct {
				Job migrateJob `json:"job"`
			}
			if err := c.Do(cmd.Context(), "POST", "/migrate/pterodactyl/import", body, &res); err != nil {
				return err
			}
			return followJob(cmd, res.Job, follow)
		},
	}
	flags(imp)
	imp.Flags().StringVar(&clientKey, "client-key", "", "a client API key, ptlc_…, of a user with access to the servers (or CLOUDIFY_PANEL_CLIENT_KEY)")
	imp.Flags().StringArrayVar(&servers, "server", nil, "panel server id, optionally =pod-name (repeatable)")
	imp.Flags().StringVar(&node, "node", "", "the Cloudify server to put them on (default: the one you are connected to)")
	imp.Flags().BoolVar(&copyFiles, "copy-files", true, "copy the servers' files")
	imp.Flags().BoolVar(&stopSource, "stop-source", false, "stop each server on the panel first, so its files are copied unchanging")
	imp.Flags().BoolVar(&start, "start", false, "start the pods once imported")
	imp.Flags().BoolVarP(&follow, "follow", "f", false, "wait and show progress")
	cmd.AddCommand(scan, imp)
	return cmd
}

func migrateDockerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "docker", Short: "Adopt Docker containers running on a Cloudify server"}
	var node string
	ls := &cobra.Command{
		Use: "ls", Short: "List a server's Docker containers and what each becomes",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Containers []struct {
					ID      string `json:"id"`
					Name    string `json:"name"`
					Pod     string `json:"pod"`
					Image   string `json:"image"`
					Running bool   `json:"running"`
					Project string `json:"project"`
					Copies  []struct {
						From string `json:"from"`
						Size int64  `json:"size"`
					} `json:"copies"`
					Publish []struct{ Port, Public int } `json:"publish"`
					Notes   []string                     `json:"notes"`
				} `json:"containers"`
			}
			if err := c.Do(cmd.Context(), "GET", "/migrate/docker?node="+node, nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Containers) == 0 {
					fmt.Println("No Docker containers on that server.")
					return
				}
				w := table("CONTAINER", "POD", "PROJECT", "IMAGE", "STATE", "DATA", "PORTS")
				for _, ct := range res.Containers {
					var size int64
					for _, cp := range ct.Copies {
						size += cp.Size
					}
					state := "stopped"
					if ct.Running {
						state = "running"
					}
					var ports []string
					for _, p := range ct.Publish {
						ports = append(ports, fmt.Sprintf("%d->%d", p.Public, p.Port))
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", ct.Name, ct.Pod, ct.Project, truncate(ct.Image, 36), state, humanBytes(uint64(size)), strings.Join(ports, ","))
				}
				w.Flush()
				for _, ct := range res.Containers {
					for _, n := range ct.Notes {
						fmt.Printf("%s: %s\n", ct.Name, n)
					}
				}
			})
		},
	}
	ls.Flags().StringVar(&node, "node", "", "the server Docker runs on (default: the one you are connected to)")
	var domain string
	var keep, follow bool
	adopt := &cobra.Command{
		Use:   "adopt <container[=pod]>...",
		Short: "Turn Docker containers into pods, with their data",
		Long: `Copies each container's settings and data (named volumes and bind-mounted folders,
with their owners) into a pod on the same server, stops the container in Docker and
switches off its restart policy. Compose projects become Cloudify projects, and
services keep their names inside them.`,
		Example: `  cloudify migrate docker adopt nextcloud nextcloud-db --node server1
  cloudify migrate docker adopt web=shop-web --domain example.dev   # ports Docker published become web.example.dev:<port>`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var choice []map[string]string
			for _, a := range args {
				id, pod, _ := strings.Cut(a, "=")
				choice = append(choice, map[string]string{"id": id, "pod": pod})
			}
			body := map[string]any{"node": node, "containers": choice, "domain": domain, "keepDocker": keep}
			var res struct {
				Job migrateJob `json:"job"`
			}
			if err := c.Do(cmd.Context(), "POST", "/migrate/docker/adopt", body, &res); err != nil {
				return err
			}
			return followJob(cmd, res.Job, follow)
		},
	}
	adopt.Flags().StringVar(&node, "node", "", "the server Docker runs on")
	adopt.Flags().StringVar(&domain, "domain", "", "publish the ports Docker published as <pod>.<domain>")
	adopt.Flags().BoolVar(&keep, "keep-docker", false, "leave the containers running in Docker (the data is copied while in use)")
	adopt.Flags().BoolVarP(&follow, "follow", "f", true, "wait and show progress")
	cmd.AddCommand(ls, adopt)
	return cmd
}

func migratePlatformCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "platform", Short: "Import apps from Coolify, Dokploy, CapRover or Portainer"}
	var purl, token, node string
	var apps []string
	var domains bool
	flags := func(c *cobra.Command) {
		c.Flags().StringVar(&purl, "url", "", "the platform's address")
		c.Flags().StringVar(&token, "token", "", "API token (Coolify), API key (Dokploy), access token (Portainer) or password (CapRover); or CLOUDIFY_PLATFORM_TOKEN")
	}
	scan := &cobra.Command{
		Use: "scan <coolify|dokploy|caprover|portainer>", Short: "List the apps and what each becomes", Args: cobra.ExactArgs(1),
		Example: `  cloudify migrate platform scan coolify --url https://coolify.example.com --token …`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Apps []struct {
					ID          string   `json:"id"`
					Name        string   `json:"name"`
					Kind        string   `json:"kind"`
					Project     string   `json:"project"`
					Environment string   `json:"environment"`
					Clean       bool     `json:"clean"`
					Notes       []string `json:"notes"`
					Domains     []struct {
						Host string `json:"host"`
					} `json:"domains"`
				} `json:"apps"`
			}
			body := map[string]string{"platform": args[0], "url": purl, "token": secretFlag(token, "CLOUDIFY_PLATFORM_TOKEN")}
			if err := c.Do(cmd.Context(), "POST", "/migrate/platform/scan", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "APP", "BECOMES", "PROJECT/ENV", "DOMAINS", "MAPS CLEANLY")
				for _, a := range res.Apps {
					var hs []string
					for _, d := range a.Domains {
						hs = append(hs, d.Host)
					}
					clean := "yes"
					if !a.Clean {
						clean = "see notes"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s/%s\t%s\t%s\n", a.ID, a.Name, a.Kind, a.Project, a.Environment, strings.Join(hs, ","), clean)
				}
				w.Flush()
				for _, a := range res.Apps {
					for _, n := range a.Notes {
						fmt.Printf("%s: %s\n", a.Name, n)
					}
				}
			})
		},
	}
	flags(scan)
	imp := &cobra.Command{
		Use: "import <coolify|dokploy|caprover|portainer>", Short: "Import chosen apps", Args: cobra.ExactArgs(1),
		Example: `  cloudify migrate platform import coolify --url https://coolify.example.com --token … --app a1b2 --app c3d4 --domains`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Results []struct {
					Name  string `json:"name"`
					OK    bool   `json:"ok"`
					Did   string `json:"did"`
					Error string `json:"error"`
				} `json:"results"`
			}
			body := map[string]any{"platform": args[0], "url": purl, "token": secretFlag(token, "CLOUDIFY_PLATFORM_TOKEN"), "apps": apps, "domains": domains, "node": node}
			if err := c.Do(cmd.Context(), "POST", "/migrate/platform/import", body, &res); err != nil {
				return err
			}
			failed := 0
			err = output(res, func() {
				for _, r := range res.Results {
					if r.OK {
						fmt.Printf("✓ %s: %s\n", r.Name, r.Did)
					} else {
						failed++
						fmt.Printf("✗ %s: %s\n", r.Name, r.Error)
					}
				}
			})
			if err == nil && failed > 0 {
				return errSilent
			}
			return err
		},
	}
	flags(imp)
	imp.Flags().StringArrayVar(&apps, "app", nil, "app id from scan (repeatable)")
	imp.Flags().BoolVar(&domains, "domains", false, "publish the apps' domains as endpoints")
	imp.Flags().StringVar(&node, "node", "", "the server to put new pods on (default: automatic)")
	cmd.AddCommand(scan, imp)
	return cmd
}

func migrateJobCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use: "jobs [id]", Short: "Show imports and their progress", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				var res struct {
					Job migrateJob `json:"job"`
				}
				if err := c.Do(cmd.Context(), "GET", "/migrate/jobs/"+args[0], nil, &res); err != nil {
					return err
				}
				return followJob(cmd, res.Job, follow)
			}
			var res struct {
				Jobs []migrateJob `json:"jobs"`
			}
			if err := c.Do(cmd.Context(), "GET", "/migrate/jobs", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "KIND", "STATE", "PODS")
				for _, j := range res.Jobs {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", j.ID, j.Kind, j.State, strings.Join(j.Pods, ","))
				}
				w.Flush()
			})
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "wait for it to finish")
	return cmd
}

// followJob prints a job, waiting for it to finish when follow is set.
func followJob(cmd *cobra.Command, j migrateJob, follow bool) error {
	c, err := client()
	if err != nil {
		return err
	}
	shown := map[string]string{}
	for {
		if !flagJSON {
			for _, s := range j.Steps {
				line := s.State
				if s.Message != "" {
					line += ": " + s.Message
				}
				if shown[s.Name] != line {
					fmt.Printf("%s  %s\n", s.Name, line)
					shown[s.Name] = line
				}
			}
		}
		if !follow || j.State != "running" {
			break
		}
		time.Sleep(2 * time.Second)
		var res struct {
			Job migrateJob `json:"job"`
		}
		if err := c.Do(cmd.Context(), "GET", "/migrate/jobs/"+j.ID, nil, &res); err != nil {
			return err
		}
		j = res.Job
	}
	if flagJSON {
		return printJSON(j)
	}
	switch j.State {
	case "running":
		fmt.Printf("Importing in the background. Follow it with: cloudify migrate jobs %s -f\n", j.ID)
	case "failed":
		return fmt.Errorf("import %s: %s", j.ID, j.Error)
	default:
		fmt.Printf("Done: %s\n", strings.Join(j.Pods, ", "))
	}
	return nil
}
